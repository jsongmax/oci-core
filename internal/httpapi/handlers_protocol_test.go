package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ocicore/internal/i18n"
	"ocicore/internal/ociclient"
	"ocicore/internal/store"
)

func TestMiddlewareRequestIDAccessLogRecoverAndHealthz(t *testing.T) {
	h := newHarness(t)
	h.api.mux.HandleFunc("GET /api/test-panic", func(http.ResponseWriter, *http.Request) {
		panic("boom-panic-test")
	})

	var logBuf bytes.Buffer
	var logMu sync.Mutex
	prevLogger := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prevLogger) })
	slog.SetDefault(slog.New(slog.NewJSONHandler(&syncWriter{mu: &logMu, w: &logBuf}, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	})))

	// 1. /api/healthz 免认证且不依赖登录，透传合法的 X-Request-ID。
	req, err := http.NewRequest(http.MethodGet, h.srv.URL+"/api/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Request-ID", "req-trace_ok.1")
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	expectStatus(t, resp, http.StatusOK)
	if gotID := resp.Header.Get("X-Request-ID"); gotID != "req-trace_ok.1" {
		t.Errorf("X-Request-ID = %q, want req-trace_ok.1", gotID)
	}
	hz := decode[map[string]any](t, resp)
	if hz["ok"] != true || hz["status"] != "ok" {
		t.Errorf("unexpected healthz payload: %+v", hz)
	}

	// 2. 含非法字符或超长的 X-Request-ID 必须被丢弃并重新生成安全十六进制 ID。
	badReq, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/api/healthz?confirm=secret-alias", nil)
	badReq.Header.Set("X-Request-ID", "evil spaces;drop=1")
	badResp, err := h.client.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	expectStatus(t, badResp, http.StatusOK)
	badResp.Body.Close()
	genID := badResp.Header.Get("X-Request-ID")
	if len(genID) != 16 || strings.ContainsAny(genID, " ;\r\n") {
		t.Errorf("expected generated 16-hex-char X-Request-ID, got %q", genID)
	}
	if sanitizeRequestID("evil\r\ninjected") != "" || sanitizeRequestID(strings.Repeat("a", 65)) != "" {
		t.Error("sanitizeRequestID should reject control characters and >64 char IDs")
	}

	// 3. 处理器发生 panic 时返回标准 500 JSON 错误，且不把连接直接掐断。
	panicResp := h.get("/api/test-panic")
	expectStatus(t, panicResp, http.StatusInternalServerError)
	if panicResp.Header.Get("X-Request-ID") == "" {
		t.Error("panic response missing X-Request-ID")
	}
	errPayload := decode[errorBody](t, panicResp)
	if errPayload.Code != "internal" || errPayload.Message == "" {
		t.Errorf("unexpected panic JSON body: %+v", errPayload)
	}

	logMu.Lock()
	logs := logBuf.String()
	logMu.Unlock()
	if !strings.Contains(logs, `"msg":"http_request"`) || !strings.Contains(logs, `"request_id":"req-trace_ok.1"`) {
		t.Errorf("access log missing http_request / request_id: %s", logs)
	}
	if strings.Contains(logs, "secret-alias") {
		t.Errorf("access log must not leak query string parameters: %s", logs)
	}
	if !strings.Contains(logs, "boom-panic-test") {
		t.Errorf("panic log missing panic value: %s", logs)
	}
}

type syncWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (sw *syncWriter) Write(p []byte) (int, error) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return sw.w.Write(p)
}

func TestDecodeJSONProtocolTrailingAndOptionalHTTP2EmptyBody(t *testing.T) {
	// 1. decodeJSON 拒绝尾随 JSON Token，且超限映射为 413。
	trailReq := httptest.NewRequest(http.MethodPost, "/api/test", strings.NewReader(`{"displayName":"a"}{"displayName":"b"}`))
	trailRec := httptest.NewRecorder()
	var dst updateVolumeRequest
	if decodeJSON(trailRec, trailReq, &dst) {
		t.Fatal("decodeJSON should reject trailing JSON object")
	}
	if trailRec.Code != http.StatusBadRequest {
		t.Errorf("trailing JSON status = %d, want 400", trailRec.Code)
	}

	oversizeBody := `{"displayName":"` + strings.Repeat("x", maxRequestBytes+1024) + `"}`
	bigReq := httptest.NewRequest(http.MethodPost, "/api/test", strings.NewReader(oversizeBody))
	bigRec := httptest.NewRecorder()
	if decodeJSON(bigRec, bigReq, &dst) {
		t.Fatal("decodeJSON should reject >256KiB body")
	}
	if bigRec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body status = %d, want 413", bigRec.Code)
	}

	// 2. decodeOptionalJSON 在 ContentLength == -1（模拟 HTTP/2 / chunked 空流）下返回 true。
	h2EmptyReq := httptest.NewRequest(http.MethodPost, "/api/network/reserved-ips", io.NopCloser(strings.NewReader("")))
	h2EmptyReq.ContentLength = -1
	h2Rec := httptest.NewRecorder()
	var optDst createReservedIPRequest
	if !decodeOptionalJSON(h2Rec, h2EmptyReq, &optDst) {
		t.Fatalf("decodeOptionalJSON should accept empty stream with ContentLength=-1, got code=%d body=%s",
			h2Rec.Code, h2Rec.Body.String())
	}

	// 3. writeJSON 遇到不可序列化的值（如 func）时不会发出空 200，而是干净返回 500 JSON。
	badMarshalRec := httptest.NewRecorder()
	writeJSON(badMarshalRec, http.StatusOK, map[string]any{"bad": func() {}})
	if badMarshalRec.Code != http.StatusInternalServerError {
		t.Fatalf("writeJSON marshal failure status = %d, want 500", badMarshalRec.Code)
	}
	var fb errorBody
	if err := json.Unmarshal(badMarshalRec.Body.Bytes(), &fb); err != nil || fb.Code != "internal" {
		t.Errorf("unexpected fallback JSON on marshal error: %s", badMarshalRec.Body.String())
	}

	// 4. isValidationError 绝不把 context / cryptobox / store 内部错误误判为 400。
	for _, internalErr := range []error{
		context.Canceled,
		context.DeadlineExceeded,
		errors.New("cryptobox: 解密失败，主密钥可能已更换或数据已损坏"),
		errors.New("sql: database is closed"),
		store.ErrNotFound,
		store.ErrConflict,
		i18n.Err("store.channel_decrypt_failed"),
		i18n.Err("store.stored_key_unparseable"),
	} {
		if isValidationError(internalErr) {
			t.Errorf("isValidationError(%v) = true, want false", internalErr)
		}
	}
	for _, validInputErr := range []error{
		i18n.Err("store.alias_required"),
		i18n.Err("store.sync_interval_range", 1),
		&inputError{msg: "bad input"},
	} {
		if !isValidationError(validInputErr) {
			t.Errorf("isValidationError(%v) = false, want true", validInputErr)
		}
	}
}

func TestSettingsConfirmForceRestartOverHTTP(t *testing.T) {
	h := newHarness(t)
	h.setupAndLogin()

	resp := h.get("/api/settings")
	expectStatus(t, resp, http.StatusOK)
	initial := decode[store.Settings](t, resp)
	if !initial.ConfirmForceRestart {
		t.Fatal("GET /api/settings default confirmForceRestart should be true")
	}

	resp = h.do(http.MethodPatch, "/api/settings", map[string]any{"confirmForceRestart": false}, true)
	expectStatus(t, resp, http.StatusOK)
	patched := decode[struct {
		Settings store.Settings `json:"settings"`
	}](t, resp)
	if patched.Settings.ConfirmForceRestart {
		t.Fatal("PATCH /api/settings confirmForceRestart=false did not take effect")
	}

	resp = h.get("/api/settings")
	expectStatus(t, resp, http.StatusOK)
	reloaded := decode[store.Settings](t, resp)
	if reloaded.ConfirmForceRestart {
		t.Fatal("GET /api/settings after PATCH should return confirmForceRestart=false")
	}
}

func TestStorageUpdateVolumeUsesGetVolumeAndBootVolumeTargetedSync(t *testing.T) {
	var listVolumesCalls atomic.Int32
	var getVolumeCalls atomic.Int32

	h := newHuntHarness(t, huntRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/volumes"):
			listVolumesCalls.Add(1)
			return huntJSONResp(http.StatusOK, `[]`), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/volumes/vol-1"):
			getVolumeCalls.Add(1)
			return huntJSONResp(http.StatusOK, `{"id":"vol-1","displayName":"data-1","sizeInGBs":100,"vpusPerGB":10,"lifecycleState":"AVAILABLE"}`), nil
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/volumes/vol-1"):
			return huntJSONResp(http.StatusOK, `{"id":"vol-1","displayName":"data-1","sizeInGBs":150,"vpusPerGB":20,"lifecycleState":"AVAILABLE"}`), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/bootVolumes/bv-1"):
			return huntJSONResp(http.StatusOK, `{"id":"bv-1","displayName":"boot-1","sizeInGBs":50,"vpusPerGB":10,"lifecycleState":"AVAILABLE"}`), nil
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/bootVolumes/bv-1"):
			return huntJSONResp(http.StatusOK, `{"id":"bv-1","displayName":"boot-1","sizeInGBs":80,"vpusPerGB":20,"lifecycleState":"AVAILABLE"}`), nil
		default:
			return huntJSONResp(http.StatusNotFound, `{"code":"NotAuthorizedOrNotFound","message":"not found"}`), nil
		}
	}))
	h.setupAndLogin()

	acc, err := h.store.CreateAccount(t.Context(), storeTestAccount(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.UpsertInstance(t.Context(), store.Instance{
		ID:             "inst-boot-1",
		AccountID:      acc.ID,
		Region:         "ap-tokyo-1",
		DisplayName:    "app-1",
		LifecycleState: "RUNNING",
		BootVolumeID:   "bv-1",
		BootVolumeGB:   50,
		BootVolumeVpus: 10,
		TimeCreated:    time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. 块存储缩容（100 -> 60 GB）必须通过 GetVolume 精准拦截（400 invalid_size），且绝不触发 ListVolumes("")。
	shrinkResp := h.do(http.MethodPatch, "/api/storage/volumes/vol-1?accountId="+acc.ID+"&region=ap-tokyo-1",
		map[string]any{"sizeInGbs": 60}, true)
	expectStatus(t, shrinkResp, http.StatusBadRequest)
	shrinkErr := decode[errorBody](t, shrinkResp)
	if shrinkErr.Code != "invalid_size" {
		t.Errorf("shrink code = %q, want invalid_size", shrinkErr.Code)
	}
	if listVolumesCalls.Load() != 0 || getVolumeCalls.Load() != 1 {
		t.Fatalf("expected 0 ListVolumes & 1 GetVolume calls, got list=%d get=%d",
			listVolumesCalls.Load(), getVolumeCalls.Load())
	}

	// 2. 合法扩容提交任务并成功。
	vpus := int64(20)
	growResp := h.do(http.MethodPatch, "/api/storage/volumes/vol-1?accountId="+acc.ID+"&region=ap-tokyo-1",
		map[string]any{"sizeInGbs": 150, "vpusPerGb": vpus}, true)
	expectStatus(t, growResp, http.StatusAccepted)
	growSub := decode[struct {
		Job store.Job `json:"job"`
	}](t, growResp)
	if job := waitJobFinished(t, h, growSub.Job.ID); job.Status != store.JobSucceeded {
		t.Fatalf("volume update job status = %s, error = %s", job.Status, job.Error)
	}

	// 3. 普通块存储卷仍支持 VPU 0（低成本档）；引导卷不支持 VPU 0，必须返回 400 invalid_vpus。
	zeroVpus := int64(0)
	volZeroResp := h.do(http.MethodPatch, "/api/storage/volumes/vol-1?accountId="+acc.ID+"&region=ap-tokyo-1",
		map[string]any{"vpusPerGb": zeroVpus}, true)
	expectStatus(t, volZeroResp, http.StatusAccepted)
	volZeroSub := decode[struct {
		Job store.Job `json:"job"`
	}](t, volZeroResp)
	if job := waitJobFinished(t, h, volZeroSub.Job.ID); job.Status != store.JobSucceeded {
		t.Fatalf("block volume vpu=0 job status = %s, error = %s", job.Status, job.Error)
	}

	bvZeroResp := h.do(http.MethodPatch, "/api/storage/boot-volumes/bv-1?accountId="+acc.ID+"&region=ap-tokyo-1",
		map[string]any{"vpusPerGb": zeroVpus}, true)
	expectStatus(t, bvZeroResp, http.StatusBadRequest)
	bvZeroErr := decode[errorBody](t, bvZeroResp)
	if bvZeroErr.Code != "invalid_vpus" {
		t.Errorf("boot volume vpu=0 code = %q, want invalid_vpus", bvZeroErr.Code)
	}

	// 4. 引导卷扩容后定向同步 instances.boot_volume_gb / boot_volume_vpus。
	bvResp := h.do(http.MethodPatch, "/api/storage/boot-volumes/bv-1?accountId="+acc.ID+"&region=ap-tokyo-1",
		map[string]any{"sizeInGbs": 80, "vpusPerGb": vpus}, true)
	expectStatus(t, bvResp, http.StatusAccepted)
	bvSub := decode[struct {
		Job store.Job `json:"job"`
	}](t, bvResp)
	if job := waitJobFinished(t, h, bvSub.Job.ID); job.Status != store.JobSucceeded {
		t.Fatalf("boot volume update job status = %s, error = %s", job.Status, job.Error)
	}
	inst, err := h.store.GetInstance(t.Context(), "inst-boot-1")
	if err != nil {
		t.Fatal(err)
	}
	if inst.BootVolumeGB != 80 || inst.BootVolumeVpus != 20 {
		t.Errorf("boot volume cache not updated: gb=%d vpus=%d", inst.BootVolumeGB, inst.BootVolumeVpus)
	}
}

func TestRescueHandlersLockContention409AndResourcesInvalidation(t *testing.T) {
	prevWait := instanceLockWait
	instanceLockWait = 25 * time.Millisecond
	t.Cleanup(func() { instanceLockWait = prevWait })

	h := newHuntHarness(t, huntRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/volumeAttachments"):
			return huntJSONResp(http.StatusOK, `{"id":"vatt-1","instanceId":"inst-rescue","volumeId":"vol-rescue","lifecycleState":"ATTACHING"}`), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/volumeAttachments"):
			return huntJSONResp(http.StatusOK, `[{"id":"vatt-1","instanceId":"inst-rescue","volumeId":"vol-rescue","lifecycleState":"ATTACHED"}]`), nil
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/volumeAttachments/vatt-1"):
			return &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/bootVolumeAttachments"):
			return huntJSONResp(http.StatusOK, `{"id":"batt-1","instanceId":"inst-rescue","bootVolumeId":"bv-rescue","lifecycleState":"ATTACHING"}`), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/bootVolumeAttachments"):
			return huntJSONResp(http.StatusOK, `[{"id":"batt-1","instanceId":"inst-rescue","bootVolumeId":"bv-rescue","lifecycleState":"ATTACHED"}]`), nil
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/bootVolumeAttachments/batt-1"):
			return &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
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
		ID:                 "inst-rescue",
		AccountID:          acc.ID,
		Region:             "ap-tokyo-1",
		AvailabilityDomain: "AD-1",
		DisplayName:        "rescue-vm",
		LifecycleState:     "STOPPED",
		VnicID:             "vnic-1",
		TimeCreated:        time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. 占用 inst-rescue 的互斥锁时，救援挂载/分离与同步解绑公网 IP 一律返回 409 instance_busy（绝不返回 408）。
	unlock, err := h.api.jobs.AcquireKey(t.Context(), "inst-rescue")
	if err != nil {
		t.Fatal(err)
	}
	lockedEndpoints := []string{
		"/api/storage/volume-attachments/attach?accountId=" + acc.ID + "&region=ap-tokyo-1&instanceId=inst-rescue&volumeId=vol-rescue",
		"/api/storage/volume-attachments/detach?accountId=" + acc.ID + "&region=ap-tokyo-1&attachmentId=vatt-1",
		"/api/storage/boot-volume-attachments/attach?accountId=" + acc.ID + "&region=ap-tokyo-1&instanceId=inst-rescue&bootVolumeId=bv-rescue",
		"/api/storage/boot-volume-attachments/detach?accountId=" + acc.ID + "&region=ap-tokyo-1&attachmentId=batt-1",
		"/api/instances/inst-rescue/unassign-ip?confirm=true",
	}
	for _, ep := range lockedEndpoints {
		resp := h.post(ep, nil)
		expectStatus(t, resp, http.StatusConflict)
		eb := decode[errorBody](t, resp)
		if eb.Code != "instance_busy" {
			t.Errorf("%s code = %q, want instance_busy", ep, eb.Code)
		}
	}
	unlock()

	// 2. 释放锁后，救援挂载与分离均正常成功并主动失效该账号的 resourcesCache。
	seedCache := func() {
		h.api.resources.put(acc.ID+"|ap-tokyo-1", &AccountResources{
			AccountID: acc.ID,
			FetchedAt: time.Now(),
		})
	}

	for _, ep := range lockedEndpoints[:4] {
		seedCache()
		resp := h.post(ep, nil)
		expectStatus(t, resp, http.StatusOK)
		resp.Body.Close()
		if _, ok := h.api.resources.get(acc.ID + "|ap-tokyo-1"); ok {
			t.Errorf("%s did not invalidate resourcesCache for account %s", ep, acc.ID)
		}
	}
}

func TestHardenedCachesMetricsWhitelistSecurityListConfirmPasswordPolicyAndMultiIPv6(t *testing.T) {
	var throttleQuota atomic.Bool
	var limitCalls atomic.Int32
	throttleQuota.Store(true)

	h := newHuntHarness(t, huntRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(r.URL.Path, "/limitValues"):
			limitCalls.Add(1)
			time.Sleep(25 * time.Millisecond)
			if throttleQuota.Load() {
				return nil, context.DeadlineExceeded
			}
			return huntJSONResp(http.StatusOK, `[{"name":"standard-a1-core-count","value":4}]`), nil
		case strings.Contains(r.URL.Path, "/resourceAvailability"):
			return huntJSONResp(http.StatusOK, `{"used":2,"available":2}`), nil
		case strings.HasSuffix(r.URL.Path, "/summarizeMetricsData"):
			return huntJSONResp(http.StatusOK, `[{"name":"CpuUtilization","aggregatedDatapoints":[]}]`), nil
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/securityLists/"):
			return huntJSONResp(http.StatusOK, `{"id":"sl-1","displayName":"default-sl","ingressSecurityRules":[],"egressSecurityRules":[]}`), nil
		case strings.HasSuffix(r.URL.Path, "/vnics/vnic-v6"):
			return huntJSONResp(http.StatusOK, `{"id":"vnic-v6","subnetId":"sub-v6","privateIp":"10.0.0.5","ipv6Addresses":["2001:db8::1","2001:db8::2"],"isPrimary":true}`), nil
		case strings.HasSuffix(r.URL.Path, "/subnets/sub-v6"):
			return huntJSONResp(http.StatusOK, `{"id":"sub-v6","vcnId":"vcn-v6","ipv6CidrBlocks":["2001:db8::/64"]}`), nil
		case r.Method == http.MethodGet && (strings.HasSuffix(r.URL.Path, "/ipv6") || strings.HasSuffix(r.URL.Path, "/ipv6s")):
			return huntJSONResp(http.StatusOK, `[{"id":"v6-1","ipAddress":"2001:db8::1","vnicId":"vnic-v6"},{"id":"v6-2","ipAddress":"2001:db8::2","vnicId":"vnic-v6"}]`), nil
		case strings.HasSuffix(r.URL.Path, "/vnicAttachments"):
			return huntJSONResp(http.StatusOK, `[{"id":"att-v6","instanceId":"inst-v6","vnicId":"vnic-v6","lifecycleState":"ATTACHED"}]`), nil
		default:
			return huntJSONResp(http.StatusOK, `[]`), nil
		}
	}))
	h.setupAndLogin()

	acc, err := h.store.CreateAccount(t.Context(), storeTestAccount(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetAccountIdentity(t.Context(), acc.ID, store.AccountIdentity{
		Regions:    []string{"ap-osaka-1", "ap-tokyo-1"},
		HomeRegion: "ap-tokyo-1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.UpsertInstance(t.Context(), store.Instance{
		ID:             "inst-v6",
		AccountID:      acc.ID,
		Region:         "ap-tokyo-1",
		CompartmentID:  acc.CompartmentOCID,
		DisplayName:    "v6-box",
		LifecycleState: "RUNNING",
		VnicID:         "vnic-v6",
		SubnetID:       "sub-v6",
		IPv6:           "2001:db8::1,2001:db8::2",
		TimeCreated:    time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. 429 / 超时部分失败绝不写入 quotaCache；恢复正常后并发请求通过 singleflight 归并。
	if !isUncacheableOCIError(&ociclient.APIError{StatusCode: http.StatusTooManyRequests, Class: ociclient.ClassThrottled}) {
		t.Fatal("429 TooManyRequests must be classified as uncacheable")
	}
	if isUncacheableOCIError(&ociclient.APIError{StatusCode: http.StatusNotFound, Class: ociclient.ClassNotAuthorized}) {
		t.Fatal("404 NotAuthorizedOrNotFound should remain cacheable for partial-IAM accounts")
	}
	r1 := h.get("/api/quota?accountId=" + acc.ID)
	expectStatus(t, r1, http.StatusOK)
	r1.Body.Close()
	if _, cached := h.api.quotas.get(acc.ID + "|ap-tokyo-1"); cached {
		t.Fatal("429 throttled quota response must NOT be cached")
	}

	throttleQuota.Store(false)
	limitCalls.Store(0)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp := h.get("/api/quota?accountId=" + acc.ID)
			expectStatus(t, resp, http.StatusOK)
			resp.Body.Close()
		}()
	}
	wg.Wait()
	// 单轮配额有 4 个 quotaSpecs；6 个并发调用归并后应仅触发 4 次 ListLimitValues，而非 24 次。
	if got := limitCalls.Load(); got != int32(len(quotaSpecs)) {
		t.Errorf("singleflight expected %d limitValues calls across 6 concurrent requests, got %d", len(quotaSpecs), got)
	}
	if _, cached := h.api.quotas.get(acc.ID + "|ap-tokyo-1"); !cached {
		t.Fatal("healthy quota response should be cached")
	}

	// 2. resources 接口拒绝未订阅或伪造的 ?region=，防止无限填充缓存键。
	for _, badRegion := range []string{"us-ashburn-1", "bogus-region-999", "evil.com/"} {
		badRes := h.get("/api/accounts/" + acc.ID + "/resources?region=" + badRegion)
		expectStatus(t, badRes, http.StatusBadRequest)
		eb := decode[errorBody](t, badRes)
		if eb.Code != "invalid_region" {
			t.Errorf("region=%q code = %q, want invalid_region", badRegion, eb.Code)
		}
	}

	// 3. metrics 接口白名单拒绝非法指标名 / MQL 注入，去重合法指标。
	badMetric := h.get("/api/instances/inst-v6/metrics?metrics=CpuUtilization,Injected[1m]{a=\"b\"}")
	expectStatus(t, badMetric, http.StatusBadRequest)
	if eb := decode[errorBody](t, badMetric); eb.Code != "invalid_metric" {
		t.Errorf("expected invalid_metric, got %+v", eb)
	}
	okMetric := h.get("/api/instances/inst-v6/metrics?metrics=CpuUtilization,CpuUtilization")
	expectStatus(t, okMetric, http.StatusOK)
	mOut := decode[struct {
		Series []struct {
			Metric string `json:"metric"`
		} `json:"series"`
	}](t, okMetric)
	if len(mOut.Series) != 1 || mOut.Series[0].Metric != "CpuUtilization" {
		t.Errorf("expected deduplicated [CpuUtilization], got %+v", mOut.Series)
	}

	// 4. password-policy 拒绝 days=0（避免误令全租户密码立即过期）。
	ppResp := h.do(http.MethodPatch, "/api/accounts/"+acc.ID+"/password-policy", map[string]any{"days": 0}, true)
	expectStatus(t, ppResp, http.StatusBadRequest)
	ppResp.Body.Close()

	// 5. security-lists 更新在全放行或空 egress 时强制要求 ?confirm=true。
	slNoConfirm := h.do(http.MethodPut, "/api/network/security-lists/sl-1?accountId="+acc.ID+"&region=ap-tokyo-1",
		map[string]any{"ingress": []any{}, "egress": []any{}}, true)
	expectStatus(t, slNoConfirm, http.StatusBadRequest)
	if eb := decode[errorBody](t, slNoConfirm); eb.Code != "confirm_required" {
		t.Errorf("empty egress without confirm expected confirm_required, got %+v", eb)
	}
	slConfirmed := h.do(http.MethodPut, "/api/network/security-lists/sl-1?accountId="+acc.ID+"&region=ap-tokyo-1&confirm=true",
		map[string]any{"ingress": []any{}, "egress": []any{}}, true)
	expectStatus(t, slConfirmed, http.StatusOK)
	slConfirmed.Body.Close()

	// 6. enable-ipv6 通过 RefreshNetwork 保留全部多 IPv6 地址，不截断成单条；overview 的 regions 排序确定。
	v6Resp := h.post("/api/instances/inst-v6/enable-ipv6", nil)
	expectStatus(t, v6Resp, http.StatusAccepted)
	v6Sub := decode[struct {
		Job store.Job `json:"job"`
	}](t, v6Resp)
	if job := waitJobFinished(t, h, v6Sub.Job.ID); job.Status != store.JobSucceeded {
		t.Fatalf("enable-ipv6 job failed: %+v", job)
	}
	instAfterV6, err := h.store.GetInstance(t.Context(), "inst-v6")
	if err != nil {
		t.Fatal(err)
	}
	if instAfterV6.IPv6 != "2001:db8::1,2001:db8::2" {
		t.Errorf("multi-IPv6 truncated after enable-ipv6: got %q, want 2001:db8::1,2001:db8::2", instAfterV6.IPv6)
	}

	ovResp := h.get("/api/overview")
	expectStatus(t, ovResp, http.StatusOK)
	ov := decode[overviewResponse](t, ovResp)
	if strings.Join(ov.Regions, ",") != "ap-osaka-1,ap-tokyo-1" {
		t.Errorf("overview regions not sorted deterministically: %v", ov.Regions)
	}

	// 7. 删除账号时一并驱逐 quotaCache 与 resourcesCache。
	h.api.resources.put(acc.ID+"|ap-tokyo-1", &AccountResources{AccountID: acc.ID, FetchedAt: time.Now()})
	delResp := h.do(http.MethodDelete, "/api/accounts/"+acc.ID+"?confirm="+acc.Alias, nil, true)
	expectStatus(t, delResp, http.StatusOK)
	delResp.Body.Close()
	if _, ok := h.api.quotas.get(acc.ID + "|ap-tokyo-1"); ok {
		t.Error("quotaCache still holds deleted account entry")
	}
	if _, ok := h.api.resources.get(acc.ID + "|ap-tokyo-1"); ok {
		t.Error("resourcesCache still holds deleted account entry")
	}
}
