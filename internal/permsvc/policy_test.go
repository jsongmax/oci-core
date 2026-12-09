package permsvc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"ocicore/internal/ociclient"
)

func TestParseStatement(t *testing.T) {
	cases := []struct {
		raw      string
		relevant bool
		ok       bool
		check    func(t *testing.T, st statement)
	}{
		{"Allow group 'OCI Core' to manage virtual-network-family in tenancy", true, true, func(t *testing.T, st statement) {
			if len(st.Groups) != 1 || st.Groups[0].Name != "OCI Core" || st.Verb != VerbManage ||
				st.ResourceType != "virtual-network-family" || st.Location != locTenancy {
				t.Errorf("解析结果不对: %+v", st)
			}
		}},
		{"allow  GROUP Admins   TO use instance-family IN compartment dev", true, true, func(t *testing.T, st statement) {
			if st.Groups[0].Name != "Admins" || st.Verb != VerbUse || st.Location != locCompartmentName || st.LocationRef != "dev" {
				t.Errorf("大小写与多余空格应被容忍: %+v", st)
			}
		}},
		{"Allow group 'Default'/'Ops to go' to read metrics in tenancy", true, true, func(t *testing.T, st statement) {
			if st.Groups[0].Domain != "Default" || st.Groups[0].Name != "Ops to go" {
				t.Errorf("引号里的 to 不应被当成关键字: %+v", st.Groups)
			}
		}},
		{"Allow group A, group id ocid1.group.oc1..x to inspect limits in tenancy", true, true, func(t *testing.T, st statement) {
			if len(st.Groups) != 2 || st.Groups[0].Name != "A" || st.Groups[1].ID != "ocid1.group.oc1..x" {
				t.Errorf("多个组: %+v", st.Groups)
			}
		}},
		{"Allow any-user to {SECURITY_LIST_UPDATE, VCN_READ} in compartment id ocid1.compartment.oc1..c", true, true, func(t *testing.T, st statement) {
			if st.Subject != subjectAnyUser || len(st.Perms) != 2 || st.Perms[0] != "SECURITY_LIST_UPDATE" ||
				st.Location != locCompartmentID {
				t.Errorf("权限列表写法: %+v", st)
			}
		}},
		{"Allow group X to manage instances in tenancy where request.permission = 'INSTANCE_CREATE'", true, true, func(t *testing.T, st statement) {
			if !st.Conditional || st.ResourceType != "instances" {
				t.Errorf("where 条件应被识别: %+v", st)
			}
		}},
		{"Deny group X to manage security-lists in tenancy", true, true, func(t *testing.T, st statement) {
			if !st.Deny {
				t.Error("应识别 Deny")
			}
		}},
		{"Allow dynamic-group fn to read buckets in tenancy", true, true, func(t *testing.T, st statement) {
			if st.Subject != subjectOther {
				t.Error("dynamic-group 与 API 用户无关")
			}
		}},
		{"Define tenancy Acceptor as ocid1.tenancy.oc1..x", false, false, nil},
		{"Endorse group X to manage all-resources in tenancy Acceptor", false, false, nil},
		{"Allow group X to frobnicate things in tenancy", true, false, nil},
		{"Allow group X manage things", true, false, nil},
	}
	for _, c := range cases {
		st, relevant, ok := parseStatement(c.raw)
		if relevant != c.relevant || ok != c.ok {
			t.Errorf("%q: relevant=%v ok=%v，期望 %v %v", c.raw, relevant, ok, c.relevant, c.ok)
			continue
		}
		if c.check != nil {
			c.check(t, st)
		}
	}
}

func view(t *testing.T, stmts ...string) *policyView {
	t.Helper()
	pv := &policyView{
		tenancyOCID: "ocid1.tenancy.oc1..t", compartmentOCID: "ocid1.tenancy.oc1..t",
		compartmentComplete: true, groupsKnown: true,
		groups: []groupInfo{{ID: "ocid1.group.oc1..g", Name: "OCI Core"}},
	}
	for _, raw := range stmts {
		st, relevant, ok := parseStatement(raw)
		if !relevant {
			continue
		}
		if !ok {
			pv.unparsed++
			continue
		}
		pv.statements = append(pv.statements, st)
	}
	return pv
}

func TestEvaluateUseVsManage(t *testing.T) {
	// issue #10 的场景：写成 use virtual-network-family，安全规则改不了。
	pv := view(t, "Allow group 'OCI Core' to use virtual-network-family in tenancy")
	if got := pv.evaluate(pSecListUpdate).Status; got != StatusMissing {
		t.Errorf("use 不包含 SECURITY_LIST_UPDATE，应为缺失，实际 %s", got)
	}
	if got := pv.evaluate(pPrivateIPAssignPub).Status; got != StatusOK {
		t.Errorf("use 包含 PRIVATE_IP_ASSIGN_PUBLIC_IP，应为可用，实际 %s", got)
	}
	if got := pv.evaluate(pIpv6Create).Status; got != StatusMissing {
		t.Errorf("IPV6_CREATE 只在 manage 里，应为缺失，实际 %s", got)
	}
}

func TestEvaluateFamiliesAndAllResources(t *testing.T) {
	pv := view(t, "Allow group 'OCI Core' to manage instance-family in tenancy")
	if pv.evaluate(pInstanceCreate).Status != StatusOK {
		t.Error("manage instance-family 应覆盖 INSTANCE_CREATE")
	}
	if pv.evaluate(pCapacityReport).Status != StatusMissing {
		t.Error("compute-capacity-reports 不属于 instance-family")
	}

	admin := view(t, "Allow group 'OCI Core' to manage all-resources in tenancy")
	for _, n := range []Need{pCapacityReport, pSecListUpdate, pUsageReportRead, pVolumeDelete} {
		if admin.evaluate(n).Status != StatusOK {
			t.Errorf("manage all-resources 应覆盖 %s", n.Perm)
		}
	}
}

func TestEvaluateSubjects(t *testing.T) {
	if view(t, "Allow group Others to manage all-resources in tenancy").evaluate(pVcnRead).Status != StatusMissing {
		t.Error("别的组的授权不应算到这个用户头上")
	}
	if view(t, "Allow any-user to inspect vcns in tenancy").evaluate(pVcnRead).Status != StatusOK {
		t.Error("any-user 对所有用户生效")
	}
	if view(t, "Allow group id ocid1.group.oc1..g to inspect vcns in tenancy").evaluate(pVcnRead).Status != StatusOK {
		t.Error("按组 OCID 引用应能匹配")
	}
	if view(t, "Allow group 'OtherDomain'/'OCI Core' to inspect vcns in tenancy").evaluate(pVcnRead).Status != StatusMissing {
		t.Error("其他身份域的同名组不是这个组")
	}
	if view(t, "Allow group 'Default'/'oci core' to inspect vcns in tenancy").evaluate(pVcnRead).Status != StatusOK {
		t.Error("默认域前缀与大小写差异应能匹配")
	}

	pv := view(t, "Allow group Others to manage all-resources in tenancy")
	pv.groupsKnown = false
	if pv.evaluate(pVcnRead).Status != StatusUnknown {
		t.Error("读不到组时不能断定缺失")
	}
}

func TestEvaluateDowngrades(t *testing.T) {
	if view(t, "Allow group 'OCI Core' to manage instances in tenancy where request.region = 'phx'").
		evaluate(pInstanceCreate).Status != StatusUnknown {
		t.Error("带 where 的授权应为无法判断")
	}
	if view(t,
		"Allow group 'OCI Core' to manage virtual-network-family in tenancy",
		"Deny group 'OCI Core' to manage security-lists in tenancy",
	).evaluate(pSecListUpdate).Status != StatusUnknown {
		t.Error("有 Deny 时应为无法判断")
	}
	if view(t, "Allow group 'OCI Core' to frobnicate things in tenancy").evaluate(pVcnRead).Status != StatusUnknown {
		t.Error("有解析失败的语句时，未授权只能算无法判断")
	}
}

func TestEvaluateCompartments(t *testing.T) {
	// 根区间账号：区间级语句覆盖不到根。
	pv := view(t, "Allow group 'OCI Core' to manage virtual-network-family in compartment dev")
	if pv.evaluate(pVcnRead).Status != StatusMissing {
		t.Error("compartment dev 的授权不覆盖根区间")
	}

	// 子区间账号。
	sub := view(t, "Allow group 'OCI Core' to manage virtual-network-family in compartment dev")
	sub.compartmentOCID, sub.compartmentName = "ocid1.compartment.oc1..dev", "dev"
	if sub.evaluate(pSecListUpdate).Status != StatusOK {
		t.Error("按名称写的子区间授权应覆盖该区间")
	}
	if sub.evaluate(pCapacityReport).Status != StatusMissing {
		t.Error("容量报告只能在租户级授予")
	}

	other := view(t, "Allow group 'OCI Core' to manage virtual-network-family in compartment parent")
	other.compartmentOCID, other.compartmentName = "ocid1.compartment.oc1..dev", "dev"
	if other.evaluate(pSecListUpdate).Status != StatusUnknown {
		t.Error("其他区间（可能是祖先）的授权应为无法判断")
	}
}

func TestFixStatements(t *testing.T) {
	got := fixStatements(map[string]Verb{"virtual-network-family": VerbManage, "compute-capacity-reports": VerbManage}, []string{"OCI Core"})
	want := []string{
		"Allow group 'OCI Core' to manage compute-capacity-reports in tenancy",
		"Allow group 'OCI Core' to manage virtual-network-family in tenancy",
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("修复建议 %q，期望 %q", got, want)
	}
	if g := fixStatements(map[string]Verb{"vcns": VerbInspect}, nil); g[0] != "Allow group <group-name> to inspect vcns in tenancy" {
		t.Errorf("不知道组名时应留占位符: %q", g)
	}
}

func TestEvaluateCapabilityProbeWins(t *testing.T) {
	pv := view(t) // 没有任何授权
	probes := map[string]probeResult{probeCapacity: {status: StatusOK}}
	var capb Capability
	for _, c := range capabilities {
		if c.Key == "capacity.report" {
			capb = c
		}
	}
	if item := evaluateCapability(capb, pv, true, probes, nil); item.Status != StatusOK {
		t.Errorf("探测成功应覆盖策略结论，实际 %s", item.Status)
	}
	probes[probeCapacity] = probeResult{status: StatusMissing}
	item := evaluateCapability(capb, view(t, "Allow group 'OCI Core' to manage all-resources in tenancy"), true, probes, nil)
	if item.Status != StatusMissing || len(item.Fix) != 1 {
		t.Errorf("探测被拒应判为缺失并给出修复建议: %+v", item)
	}
}

func TestEvaluateAuditCapability(t *testing.T) {
	if got := view(t, "Allow group 'OCI Core' to inspect audit-events in tenancy").evaluate(pAuditEventsRead).Status; got != StatusMissing {
		t.Errorf("inspect 不满足 AUDIT_EVENT_READ，期望缺失，实际 %s", got)
	}
	if got := view(t, "Allow group 'OCI Core' to read audit-events in tenancy").evaluate(pAuditEventsRead).Status; got != StatusOK {
		t.Errorf("read audit-events 应满足 AUDIT_EVENT_READ，实际 %s", got)
	}
	if got := view(t, "Allow group 'OCI Core' to read all-resources in tenancy").evaluate(pAuditEventsRead).Status; got != StatusOK {
		t.Errorf("read all-resources 应满足 AUDIT_EVENT_READ，实际 %s", got)
	}

	var capb Capability
	for _, c := range capabilities {
		if c.Key == "account.audit" {
			capb = c
		}
	}
	if capb.Key == "" || capb.Probe != probeAudit {
		t.Fatalf("未正确注册 account.audit 能力: %+v", capb)
	}
	okItem := evaluateCapability(capb, view(t), false, map[string]probeResult{probeAudit: {status: StatusOK}}, nil)
	if okItem.Status != StatusOK || okItem.Needs[0].Via != "ListEvents" {
		t.Errorf("probeAudit 成功应判为可用: %+v", okItem)
	}
	missItem := evaluateCapability(capb, view(t), false, map[string]probeResult{probeAudit: {status: StatusMissing}}, []string{"OCI Core"})
	if missItem.Status != StatusMissing || len(missItem.Fix) != 1 ||
		missItem.Fix[0] != "Allow group 'OCI Core' to read audit-events in tenancy" {
		t.Errorf("probeAudit 被拒应给出 read audit-events 修复语句: %+v", missItem)
	}
}

func TestEvaluateDenyRespectsCompartmentScopeAndGroupUncertainty(t *testing.T) {
	// 1. 针对无关子区间（sandbox）的 Deny 绝不应误伤根区间或另一个已知子区间。
	rootPV := view(t,
		"Allow group 'OCI Core' to manage virtual-network-family in tenancy",
		"Deny group 'OCI Core' to manage security-lists in compartment sandbox",
	)
	if got := rootPV.evaluate(pSecListUpdate); got.Status != StatusOK {
		t.Errorf("compartment sandbox 的 Deny 不应覆盖根区间，期望 StatusOK，实际 %+v", got)
	}

	// 2. 针对同一子区间（dev）的 Deny 必须生效并降级为 StatusUnknown (perm.why.deny)。
	devPV := view(t,
		"Allow group 'OCI Core' to manage virtual-network-family in compartment dev",
		"Deny group 'OCI Core' to manage security-lists in compartment dev",
	)
	devPV.compartmentOCID = "ocid1.compartment.oc1..dev"
	devPV.compartmentName = "dev"
	if got := devPV.evaluate(pSecListUpdate); got.Status != StatusUnknown || got.ReasonKey != "perm.why.deny" {
		t.Errorf("命中当前区间的 Deny 应降级为 perm.why.deny，实际 %+v", got)
	}

	// 3. 当用户组列表不可读（!groupsKnown）时，即使存在 Allow any-user，
	// 只要存在覆盖该区间的组级 Deny，也不能盲目判定为 StatusOK，必须降级为 perm.why.deny。
	unknownGroupDeny := view(t,
		"Allow any-user to manage virtual-network-family in tenancy",
		"Deny group Restricted to manage security-lists in tenancy",
	)
	unknownGroupDeny.groupsKnown = false
	unknownGroupDeny.groups = nil
	if got := unknownGroupDeny.evaluate(pSecListUpdate); got.Status != StatusUnknown || got.ReasonKey != "perm.why.deny" {
		t.Errorf("!groupsKnown 时遇到租户级组 Deny 必须降级为 perm.why.deny，实际 %+v", got)
	}
}

type permRoundTripFunc func(*http.Request) (*http.Response, error)

func (f permRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProbesSendLimitOneAndUseRegionalARMCoresLimitName(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	creds := &ociclient.Credentials{
		TenancyOCID: "ocid1.tenancy.oc1..aaaatest",
		UserOCID:    "ocid1.user.oc1..aaaauser",
		Fingerprint: ociclient.FingerprintOf(&rsaKey.PublicKey),
		Region:      "ap-tokyo-1",
		PrivateKey:  rsaKey,
	}

	var mu sync.Mutex
	queries := map[string]url.Values{}

	client, err := ociclient.New(creds, ociclient.WithHTTPClient(&http.Client{
		Transport: permRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			queries[r.URL.Path] = r.URL.Query()
			mu.Unlock()

			h := make(http.Header)
			h.Set("Content-Type", "application/json")
			h.Set("opc-next-page", "should-not-follow")
			body := `[]`
			if strings.Contains(r.URL.Path, "summarizeUsages") {
				body = `{"items":[]}`
			} else if strings.Contains(r.URL.Path, "computeCapacityReports") {
				body = `{"shapeAvailabilities":[]}`
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     h,
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	}))
	if err != nil {
		t.Fatal(err)
	}

	_ = Check(context.Background(), client, "")

	mu.Lock()
	defer mu.Unlock()

	for _, path := range []string{"/20160918/vcns", "/20160918/volumes", "/20190729/limitValues"} {
		q, ok := queries[path]
		if !ok {
			t.Fatalf("未观察到探测请求 %s，实际路径: %v", path, queries)
		}
		if got := q.Get("limit"); got != "1" {
			t.Errorf("探测 %s 应携带 limit=1，实际 %q", path, got)
		}
	}
	if gotName := queries["/20190729/limitValues"].Get("name"); gotName != ociclient.LimitARMCores {
		t.Errorf("probeLimits name = %q，期望 ociclient.LimitARMCores (%q)", gotName, ociclient.LimitARMCores)
	}
}
