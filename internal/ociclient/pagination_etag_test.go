package ociclient

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testHTTPClient(fn roundTripFunc) *http.Client {
	return &http.Client{Transport: fn}
}

func testJSONResponse(status int, headers map[string]string, body string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	for k, v := range headers {
		h.Set(k, v)
	}
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestNarrowedOracleHostSuffixesRejectNonIdentityHosts(t *testing.T) {
	rejected := []string{
		"https://www.oracle.com",
		"https://login.oracle.com",
		"https://mybucket.objectstorage.ap-tokyo-1.oraclecloud.com",
		"https://fn123.functions.oci.oraclecloud.com",
		"https://iaas.ap-tokyo-1.oraclecloud.com",
		"https://identity.oraclecloud.com", // 缺少租户域子标签前缀
	}
	for _, raw := range rejected {
		if got, err := oracleBaseURL(raw); err == nil {
			t.Errorf("非身份域主机 %q 必须被拒，却通过为 %q", raw, got)
		}
	}

	accepted := []string{
		"https://idcs-12345.identity.oraclecloud.com",
		"https://idcs-gov.identity.oraclegovcloud.com",
		"https://idcs-uk.identity.oraclegovcloud.uk",
	}
	for _, raw := range accepted {
		if _, err := oracleBaseURL(raw); err != nil {
			t.Errorf("合法身份域主机 %q 不应被拒: %v", raw, err)
		}
	}
}

func TestMQLQuerySanitizationPreventsInjection(t *testing.T) {
	q1 := InstanceMetricQuery(
		`CpuUtilization[1m]{}.mean(); Evil`,
		`ocid1.instance.oc1.tyo.abc" || compartmentId = "other`,
		`1m]; Evil[5m`,
		`mean().hack`,
	)
	for _, banned := range []string{`;`, `||`, `}` + `.` + `mean();`, `" ||`} {
		if strings.Contains(q1, banned) {
			t.Errorf("InstanceMetricQuery 未剥离注入片段 %q: %s", banned, q1)
		}
	}
	if strings.Count(q1, `"`) != 2 || strings.Count(q1, `{`) != 1 || strings.Count(q1, `}`) != 1 {
		t.Errorf("净化后的 MQL 语法结构异常: %s", q1)
	}

	// 正常合法参数完全保持原样。
	clean := InstanceMetricQuery(MetricCPUUtilization, "ocid1.instance.oc1.ap-tokyo-1.aaaa_bbb-123", "5m", "mean")
	want := `CpuUtilization[5m]{resourceId = "ocid1.instance.oc1.ap-tokyo-1.aaaa_bbb-123"}.mean()`
	if clean != want {
		t.Errorf("合法 MQL = %q，期望 %q", clean, want)
	}

	vq := VnicMetricQuery(MetricVnicToNetworkBytes+`"}`, `ocid1.vnic.oc1..xyz" || a="b`, `1h]`)
	wantVQ := `VnicToNetworkBytes[1h]{resourceId = "ocid1.vnic.oc1..xyzab"}.sum()`
	if vq != wantVQ {
		t.Errorf("VnicMetricQuery = %q，期望 %q", vq, wantVQ)
	}

	c, err := New(testCreds(t, testKey(t)), WithHTTPClient(testHTTPClient(func(r *http.Request) (*http.Response, error) {
		return testJSONResponse(http.StatusOK, nil, `[]`), nil
	})))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.SummarizeMetrics(context.Background(), MetricQuery{
		Namespace: "oci_computeagent;bad",
		Query:     clean,
		StartTime: time.Now().Add(-time.Hour),
		EndTime:   time.Now(),
	}); err == nil {
		t.Error("非法 Namespace 应当被 SummarizeMetrics 拒绝")
	}
}

func TestETagIfMatchPaginatedListsAndSingleItemLimitHelpers(t *testing.T) {
	ctx := context.Background()
	var gotRouteIfMatch, gotSecIfMatch string
	var vcnLimitCalls int

	c, err := New(testCreds(t, testKey(t)), WithHTTPClient(testHTTPClient(func(r *http.Request) (*http.Response, error) {
		page := r.URL.Query().Get("page")
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/routeTables/"):
			return testJSONResponse(http.StatusOK, map[string]string{"etag": "rt-etag-v1"}, `{"id":"rt-1","routeRules":[]}`), nil
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/routeTables/"):
			gotRouteIfMatch = r.Header.Get("If-Match")
			return testJSONResponse(http.StatusOK, map[string]string{"etag": "rt-etag-v2"}, `{"id":"rt-1","routeRules":[]}`), nil

		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/securityLists/"):
			return testJSONResponse(http.StatusOK, map[string]string{"etag": "sl-etag-v1"}, `{"id":"sl-1"}`), nil
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/securityLists/"):
			gotSecIfMatch = r.Header.Get("If-Match")
			return testJSONResponse(http.StatusOK, map[string]string{"etag": "sl-etag-v2"}, `{"id":"sl-1"}`), nil

		case strings.HasSuffix(r.URL.Path, "/instanceConsoleConnections"):
			if page == "" {
				return testJSONResponse(http.StatusOK, map[string]string{"opc-next-page": "p2"}, `[{"id":"cc-1"}]`), nil
			}
			return testJSONResponse(http.StatusOK, nil, `[{"id":"cc-2"}]`), nil

		case strings.HasSuffix(r.URL.Path, "/internetGateways"):
			if page == "" {
				return testJSONResponse(http.StatusOK, map[string]string{"opc-next-page": "p2"}, `[{"id":"igw-1"}]`), nil
			}
			return testJSONResponse(http.StatusOK, nil, `[{"id":"igw-2"}]`), nil

		case strings.HasSuffix(r.URL.Path, "/privateIps"):
			if page == "" {
				return testJSONResponse(http.StatusOK, map[string]string{"opc-next-page": "p2"}, `[{"id":"pip-1"}]`), nil
			}
			return testJSONResponse(http.StatusOK, nil, `[{"id":"pip-2"}]`), nil

		case strings.HasSuffix(r.URL.Path, "/ipv6"):
			if page == "" {
				return testJSONResponse(http.StatusOK, map[string]string{"opc-next-page": "p2"}, `[{"id":"v6-1"}]`), nil
			}
			return testJSONResponse(http.StatusOK, nil, `[{"id":"v6-2"}]`), nil

		case strings.HasSuffix(r.URL.Path, "/domains"):
			if page == "" {
				return testJSONResponse(http.StatusOK, map[string]string{"opc-next-page": "p2"}, `[{"id":"dom-1"}]`), nil
			}
			return testJSONResponse(http.StatusOK, nil, `[{"id":"dom-2"}]`), nil

		case strings.HasSuffix(r.URL.Path, "/vcns"):
			vcnLimitCalls++
			if r.URL.Query().Get("limit") != "1" {
				t.Errorf("ListVcnsLimit(1) 应传 limit=1，实际 %q", r.URL.Query().Get("limit"))
			}
			return testJSONResponse(http.StatusOK, map[string]string{"opc-next-page": "more"}, `[{"id":"vcn-1"}]`), nil
		default:
			return testJSONResponse(http.StatusOK, nil, `[]`), nil
		}
	})))
	if err != nil {
		t.Fatal(err)
	}

	// 1. ETag 与 If-Match 往返验证。
	rt, err := c.GetRouteTable(ctx, "ap-tokyo-1", "rt-1")
	if err != nil || rt.ETag != "rt-etag-v1" {
		t.Fatalf("GetRouteTable 应提取 ETag=rt-etag-v1，实际 rt=%+v err=%v", rt, err)
	}
	rt2, err := c.UpdateRouteTableWithMatch(ctx, "ap-tokyo-1", "rt-1", UpdateRouteTableRequest{
		RouteRules: nil,
		IfMatch:    rt.ETag,
	})
	if err != nil || gotRouteIfMatch != "rt-etag-v1" || rt2.ETag != "rt-etag-v2" {
		t.Fatalf("UpdateRouteTableWithMatch If-Match=%q newETag=%q err=%v", gotRouteIfMatch, rt2.ETag, err)
	}

	sl, err := c.GetSecurityList(ctx, "ap-tokyo-1", "sl-1")
	if err != nil || sl.ETag != "sl-etag-v1" {
		t.Fatalf("GetSecurityList 应提取 ETag=sl-etag-v1，实际 sl=%+v err=%v", sl, err)
	}
	sl2, err := c.UpdateSecurityList(WithIfMatch(ctx, sl.ETag), "ap-tokyo-1", "sl-1", nil, nil)
	if err != nil || gotSecIfMatch != "sl-etag-v1" || sl2.ETag != "sl-etag-v2" {
		t.Fatalf("UpdateSecurityList(WithIfMatch) If-Match=%q newETag=%q err=%v", gotSecIfMatch, sl2.ETag, err)
	}

	// 2. 5 个翻页列表接口均应跨页聚合全部条目。
	if ccs, err := c.ListConsoleConnections(ctx, "ap-tokyo-1", "", "inst-1"); err != nil || len(ccs) != 2 {
		t.Errorf("ListConsoleConnections 应翻页拿到 2 条，实际 len=%d err=%v", len(ccs), err)
	}
	if igws, err := c.ListInternetGateways(ctx, "ap-tokyo-1", "", "vcn-1"); err != nil || len(igws) != 2 {
		t.Errorf("ListInternetGateways 应翻页拿到 2 条，实际 len=%d err=%v", len(igws), err)
	}
	if pips, err := c.ListPrivateIPs(ctx, "ap-tokyo-1", "vnic-1"); err != nil || len(pips) != 2 {
		t.Errorf("ListPrivateIPs 应翻页拿到 2 条，实际 len=%d err=%v", len(pips), err)
	}
	if v6s, err := c.ListIpv6s(ctx, "ap-tokyo-1", "vnic-1"); err != nil || len(v6s) != 2 {
		t.Errorf("ListIpv6s 应翻页拿到 2 条，实际 len=%d err=%v", len(v6s), err)
	}
	if doms, err := c.ListDomains(ctx, "ap-tokyo-1", ""); err != nil || len(doms) != 2 {
		t.Errorf("ListDomains 应翻页拿到 2 条，实际 len=%d err=%v", len(doms), err)
	}

	// 3. ListVcnsLimit(..., 1) 即使响应带 opc-next-page 也只请求 1 页即停。
	vcns, err := c.ListVcnsLimit(ctx, "ap-tokyo-1", "", 1)
	if err != nil || len(vcns) != 1 || vcnLimitCalls != 1 {
		t.Errorf("ListVcnsLimit(1) 应只发 1 次请求，实际 calls=%d len=%d err=%v", vcnLimitCalls, len(vcns), err)
	}
}
