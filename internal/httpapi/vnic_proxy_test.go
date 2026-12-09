package httpapi

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ocicore/internal/store"
)

func waitJobFinished(t *testing.T, h *harness, jobID string) store.Job {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		resp := h.get("/api/jobs/" + jobID)
		expectStatus(t, resp, http.StatusOK)
		job := decode[store.Job](t, resp)
		if store.JobFinished(job.Status) {
			return job
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待后台任务 %s 结束超时，当前状态 %+v", jobID, job)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestHandleChangePublicIPAuditsAndRefreshesOnPartialFailure(t *testing.T) {
	var oldDeleted atomic.Bool

	h := newHuntHarness(t, huntRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/privateIps"):
			return huntJSONResp(http.StatusOK, `[{"id":"priv-1","vnicId":"vnic-1","ipAddress":"10.0.0.10","isPrimary":true}]`), nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/publicIps/actions/getByPrivateIpId"):
			if oldDeleted.Load() {
				return huntJSONResp(http.StatusNotFound, `{"code":"NotAuthorizedOrNotFound","message":"none"}`), nil
			}
			return huntJSONResp(http.StatusOK, `{"id":"pub-old","ipAddress":"203.0.113.10","lifetime":"EPHEMERAL","privateIpId":"priv-1"}`), nil
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/publicIps/pub-old"):
			oldDeleted.Store(true)
			return &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/publicIps"):
			return huntJSONResp(http.StatusBadRequest, `{"code":"InvalidParameter","message":"create new ip failed"}`), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/vnicAttachments"):
			return huntJSONResp(http.StatusOK, `[{"id":"att-1","instanceId":"inst-1","vnicId":"vnic-1","lifecycleState":"ATTACHED"}]`), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/vnics/vnic-1"):
			pub := "203.0.113.10"
			if oldDeleted.Load() {
				pub = ""
			}
			return huntJSONResp(http.StatusOK, `{"id":"vnic-1","subnetId":"sub-1","publicIp":"`+pub+`","privateIp":"10.0.0.10","isPrimary":true}`), nil
		default:
			return huntJSONResp(http.StatusOK, `[]`), nil
		}
	}))
	h.setupAndLogin()

	acc, err := h.store.CreateAccount(t.Context(), storeTestAccount(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.UpsertInstance(t.Context(), store.Instance{
		ID:             "inst-1",
		AccountID:      acc.ID,
		Region:         "ap-tokyo-1",
		CompartmentID:  acc.CompartmentOCID,
		DisplayName:    "web-1",
		LifecycleState: "RUNNING",
		VnicID:         "vnic-1",
		SubnetID:       "sub-1",
		PublicIP:       "203.0.113.10",
		PrivateIP:      "10.0.0.10",
		TimeCreated:    time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	resp := h.post("/api/instances/inst-1/change-ip?confirm=true", nil)
	expectStatus(t, resp, http.StatusAccepted)
	sub := decode[struct {
		Job store.Job `json:"job"`
	}](t, resp)

	job := waitJobFinished(t, h, sub.Job.ID)
	if job.Status != store.JobFailed {
		t.Fatalf("第二步申请新 IP 失败时任务应为 failed，实际 %+v", job)
	}

	// 1) 实例缓存必须立即刷新（旧公网 IP 已在 OCI 侧释放，不能继续留在缓存里误导用户）。
	fresh, err := h.store.GetInstance(t.Context(), "inst-1")
	if err != nil {
		t.Fatal(err)
	}
	if fresh.PublicIP != "" {
		t.Errorf("旧公网 IP 已删除后实例缓存应刷新为空，实际 %q", fresh.PublicIP)
	}

	// 2) 审计日志必须记录这次半成品变更（含旧 IP 203.0.113.10 且 result=fail）。
	entries, _, err := h.store.ListAudit(t.Context(), store.AuditFilter{Action: "instance_change_ip", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Result != "fail" || !strings.Contains(entries[0].Detail, "203.0.113.10") {
		t.Fatalf("半成品换 IP 必须写入 fail 审计记录并包含旧 IP，实际 %+v", entries)
	}
}

func TestAttachAndDetachVnicPollDirectlyWithoutEventBus(t *testing.T) {
	origPoll := vnicSettlePollInterval
	vnicSettlePollInterval = 10 * time.Millisecond
	t.Cleanup(func() { vnicSettlePollInterval = origPoll })

	var attachPolls atomic.Int32
	var detached atomic.Bool

	h := newHuntHarness(t, huntRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/instances/inst-vnic"):
			return huntJSONResp(http.StatusOK, `{"id":"inst-vnic","shape":"VM.Standard.A1.Flex","lifecycleState":"RUNNING","shapeConfig":{"maxVnicAttachments":2}}`), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/subnets/sub-1"):
			return huntJSONResp(http.StatusOK, `{"id":"sub-1","displayName":"public-sub","prohibitPublicIpOnVnic":false}`), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/vnicAttachments"):
			if detached.Load() {
				return huntJSONResp(http.StatusOK, `[{"id":"att-pri","instanceId":"inst-vnic","vnicId":"vnic-pri","lifecycleState":"ATTACHED"}]`), nil
			}
			if attachPolls.Load() >= 2 {
				return huntJSONResp(http.StatusOK, `[
					{"id":"att-pri","instanceId":"inst-vnic","vnicId":"vnic-pri","lifecycleState":"ATTACHED"},
					{"id":"att-sec","instanceId":"inst-vnic","vnicId":"vnic-sec","lifecycleState":"ATTACHED"}
				]`), nil
			}
			return huntJSONResp(http.StatusOK, `[{"id":"att-pri","instanceId":"inst-vnic","vnicId":"vnic-pri","lifecycleState":"ATTACHED"}]`), nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/vnicAttachments"):
			return huntJSONResp(http.StatusOK, `{"id":"att-sec","instanceId":"inst-vnic","lifecycleState":"ATTACHING"}`), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/vnicAttachments/att-sec"):
			if detached.Load() {
				return huntJSONResp(http.StatusNotFound, `{"code":"NotAuthorizedOrNotFound","message":"gone"}`), nil
			}
			if attachPolls.Add(1) < 2 {
				return huntJSONResp(http.StatusOK, `{"id":"att-sec","instanceId":"inst-vnic","lifecycleState":"ATTACHING"}`), nil
			}
			return huntJSONResp(http.StatusOK, `{"id":"att-sec","instanceId":"inst-vnic","vnicId":"vnic-sec","lifecycleState":"ATTACHED"}`), nil
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/vnicAttachments/att-sec"):
			detached.Store(true)
			return &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/vnics/vnic-pri"):
			return huntJSONResp(http.StatusOK, `{"id":"vnic-pri","subnetId":"sub-1","publicIp":"198.51.100.1","privateIp":"10.0.0.2","isPrimary":true}`), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/vnics/vnic-sec"):
			return huntJSONResp(http.StatusOK, `{"id":"vnic-sec","subnetId":"sub-1","displayName":"eth1","publicIp":"198.51.100.2","privateIp":"10.0.0.3","isPrimary":false}`), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/privateIps"):
			return huntJSONResp(http.StatusOK, `[]`), nil
		default:
			return huntJSONResp(http.StatusOK, `{}`), nil
		}
	}))
	h.setupAndLogin()
	t.Cleanup(h.api.instances.Wait)

	// 刻意提前关闭 UI 事件总线：旧版依赖 Bus.Subscribe 的 waitVnicSettled 会直接报 event_stream_closed，
	// 新版直接轮询 OCI 挂载状态，完全不受 UI 总线丢帧或关闭影响。
	h.bus.Close()

	acc, err := h.store.CreateAccount(t.Context(), storeTestAccount(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.UpsertInstance(t.Context(), store.Instance{
		ID:             "inst-vnic",
		AccountID:      acc.ID,
		Region:         "ap-tokyo-1",
		CompartmentID:  acc.CompartmentOCID,
		DisplayName:    "multi-nic",
		LifecycleState: "RUNNING",
		VnicID:         "vnic-pri",
		SubnetID:       "sub-1",
		PublicIP:       "198.51.100.1",
		PrivateIP:      "10.0.0.2",
		TimeCreated:    time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	// 1) 挂载附属网卡并等待落定。
	resp := h.post("/api/instances/inst-vnic/vnics", map[string]any{
		"subnetId":       "sub-1",
		"displayName":    "eth1",
		"assignPublicIp": true,
	})
	expectStatus(t, resp, http.StatusAccepted)
	attachSub := decode[struct {
		Job store.Job `json:"job"`
	}](t, resp)

	attachJob := waitJobFinished(t, h, attachSub.Job.ID)
	if attachJob.Status != store.JobSucceeded {
		t.Fatalf("挂载附属网卡任务应成功，实际 %+v", attachJob)
	}
	afterAttach, err := h.store.GetInstance(t.Context(), "inst-vnic")
	if err != nil {
		t.Fatal(err)
	}
	if afterAttach.SecondaryIPv4 != "198.51.100.2" {
		t.Errorf("挂载落定后 SecondaryIPv4 应刷新为 198.51.100.2，实际 %q", afterAttach.SecondaryIPv4)
	}

	// 2) 分离附属网卡并等待落定。
	resp = h.do("DELETE", "/api/instances/inst-vnic/vnics/att-sec?confirm=true", nil, true)
	expectStatus(t, resp, http.StatusAccepted)
	detachSub := decode[struct {
		Job store.Job `json:"job"`
	}](t, resp)

	detachJob := waitJobFinished(t, h, detachSub.Job.ID)
	if detachJob.Status != store.JobSucceeded {
		t.Fatalf("分离附属网卡任务应成功，实际 %+v", detachJob)
	}
	afterDetach, err := h.store.GetInstance(t.Context(), "inst-vnic")
	if err != nil {
		t.Fatal(err)
	}
	if afterDetach.SecondaryIPv4 != "" {
		t.Errorf("分离落定后 SecondaryIPv4 应清空，实际 %q", afterDetach.SecondaryIPv4)
	}
}
