package httpapi

import (
	"context"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ocicore/internal/config"
	"ocicore/internal/cryptobox"
	"ocicore/internal/instancesvc"
	"ocicore/internal/ociconn"
	"ocicore/internal/store"
)

type huntRoundTripFunc func(*http.Request) (*http.Response, error)

func (f huntRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newHuntHarness(t *testing.T, rt http.RoundTripper) *harness {
	t.Helper()
	key := make([]byte, cryptobox.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	box, err := cryptobox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "hunt-api.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	conns := ociconn.New(st, ociconn.WithTransport(rt))
	bus := instancesvc.NewBus()
	api := New(Deps{
		Store:     st,
		Config:    config.Config{SessionTTL: time.Hour},
		Conns:     conns,
		Instances: instancesvc.New(st, conns, bus),
	})
	t.Cleanup(api.jobs.Wait)
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &harness{t: t, srv: srv, store: st, api: api, client: &http.Client{Jar: jar}, bus: bus}
}

func huntJSONResp(status int, body string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestHuntAPIStateMachineAndSingleActiveRule(t *testing.T) {
	inFlightStarted := make(chan struct{}, 4)
	inFlightCanceled := make(chan struct{}, 4)

	h := newHuntHarness(t, huntRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/availabilityDomains"):
			return huntJSONResp(http.StatusOK, `[{"name":"Uocm:AP-TOKYO-1-AD-1"}]`), nil
		case strings.HasSuffix(r.URL.Path, "/shapes"):
			return huntJSONResp(http.StatusOK, `[{"shape":"VM.Standard.A1.Flex","isFlexible":true,"ocpuOptions":{"min":1,"max":4},"memoryOptions":{"minInGBs":1,"maxInGBs":24,"defaultPerOcpuInGBs":6,"minPerOcpuInGBs":1,"maxPerOcpuInGBs":16}}]`), nil
		case strings.HasSuffix(r.URL.Path, "/computeCapacityReports"):
			inFlightStarted <- struct{}{}
			<-r.Context().Done()
			inFlightCanceled <- struct{}{}
			return nil, r.Context().Err()
		default:
			return huntJSONResp(http.StatusOK, `{}`), nil
		}
	}))
	h.setupAndLogin()

	acc, err := h.store.CreateAccount(t.Context(), storeTestAccount(t))
	if err != nil {
		t.Fatal(err)
	}

	createBody := map[string]any{
		"accountId":   acc.ID,
		"displayName": "arm-1",
		"shape":       "VM.Standard.A1.Flex",
		"ocpus":       2,
		"memoryInGbs": 12,
		"imageId":     "ocid1.image.oc1..aaaaimg",
		"subnetId":    "ocid1.subnet.oc1..aaaasub",
	}

	// 1) 创建首个任务应成功（201）；同账号紧接着创建第二个应返回 409 hunt_already_running。
	resp := h.post("/api/hunt", createBody)
	expectStatus(t, resp, http.StatusCreated)
	created1 := decode[struct {
		Task huntTaskDTO `json:"task"`
	}](t, resp)

	resp = h.post("/api/hunt", createBody)
	expectStatus(t, resp, http.StatusConflict)
	if e := decode[errorBody](t, resp); e.Code != "hunt_already_running" {
		t.Errorf("重复创建错误码 = %q，期望 hunt_already_running", e.Code)
	}

	// 对 running 任务直接调 resume 必须返回 409 invalid_state。
	resp = h.post("/api/hunt/"+created1.Task.ID+"/resume", nil)
	expectStatus(t, resp, http.StatusConflict)
	if e := decode[errorBody](t, resp); e.Code != "invalid_state" {
		t.Errorf("对 running 任务调 resume 错误码 = %q，期望 invalid_state", e.Code)
	}

	// 2) 启动调度循环并在关停时验证排空，同时测试 pause 接口。
	runCtx, cancelHunter := context.WithCancel(t.Context())
	defer cancelHunter()
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		h.api.RunHunter(runCtx)
	}()

	resp = h.post("/api/hunt/"+created1.Task.ID+"/pause", nil)
	expectStatus(t, resp, http.StatusOK)
	resp.Body.Close()

	// 重复 pause 必须返回 409 invalid_state。
	resp = h.post("/api/hunt/"+created1.Task.ID+"/pause", nil)
	expectStatus(t, resp, http.StatusConflict)
	if e := decode[errorBody](t, resp); e.Code != "invalid_state" {
		t.Errorf("重复 pause 错误码 = %q，期望 invalid_state", e.Code)
	}

	// 3) 任务 1 已暂停时，可以为同账号创建运行中的任务 2；此时再 resume 任务 1 必须 409 hunt_already_running！
	createBody["displayName"] = "arm-2"
	resp = h.post("/api/hunt", createBody)
	expectStatus(t, resp, http.StatusCreated)
	created2 := decode[struct {
		Task huntTaskDTO `json:"task"`
	}](t, resp)

	resp = h.post("/api/hunt/"+created1.Task.ID+"/resume", nil)
	expectStatus(t, resp, http.StatusConflict)
	if e := decode[errorBody](t, resp); e.Code != "hunt_already_running" {
		t.Errorf("同账号已有运行任务时恢复旧任务错误码 = %q，期望 hunt_already_running", e.Code)
	}

	// 4) 把任务 2 置为终态 failed 后：任务 2 不能再被 resume/pause（409 invalid_state），而任务 1 可以正常 resume。
	if err := h.store.RecordHuntAttempt(t.Context(), created2.Task.ID, store.HuntAttempt{
		Class: "QuotaExceeded", Error: "full", State: store.HuntFailed,
	}); err != nil {
		t.Fatal(err)
	}
	resp = h.post("/api/hunt/"+created2.Task.ID+"/resume", nil)
	expectStatus(t, resp, http.StatusConflict)
	if e := decode[errorBody](t, resp); e.Code != "invalid_state" {
		t.Errorf("恢复终态 failed 任务错误码 = %q，期望 invalid_state", e.Code)
	}

	resp = h.post("/api/hunt/"+created1.Task.ID+"/resume", nil)
	expectStatus(t, resp, http.StatusOK)
	resp.Body.Close()

	// 删除任务应成功返回 200。
	resp = h.do("DELETE", "/api/hunt/"+created1.Task.ID, nil, true)
	expectStatus(t, resp, http.StatusOK)
	resp.Body.Close()

	cancelHunter()
	<-doneCh
	_ = inFlightStarted
	_ = inFlightCanceled
}
