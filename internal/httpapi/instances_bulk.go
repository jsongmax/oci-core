package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ocicore/internal/i18n"
	"ocicore/internal/jobsvc"
	"ocicore/internal/ociclient"
	"ocicore/internal/store"
)

type bulkRequest struct {
	InstanceIDs []string `json:"instanceIds"`
	Action      string   `json:"action"`
	Force       bool     `json:"force"`
}

type bulkResult struct {
	InstanceID string `json:"instanceId"`
	Name       string `json:"name"`
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
}

// maxBulkSize 限制单次批量操作的规模。
//
// 上限的意义不在于性能，而在于防呆：一次误选把三十台机器全关掉
// 的代价太大，超过这个数应当分批执行并逐批确认。
const maxBulkSize = 20

// handleBulkAction 批量执行开关机。
//
// 刻意不支持批量终止：那是 L3 操作，必须逐台输名确认。
func (s *Server) handleBulkAction(w http.ResponseWriter, r *http.Request) {
	var req bulkRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	policy, err := s.st.Settings(r.Context())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if !policy.AllowBulkActions {
		writeError(w, http.StatusForbidden, "bulk_disabled", i18n.M("api.bulk_disabled"))
		return
	}

	action := strings.ToUpper(strings.TrimSpace(req.Action))
	if err := ociclient.ValidateAction(action); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_action", err.Error())
		return
	}
	if isForcefulAction(action) && !req.Force {
		writeError(w, http.StatusBadRequest, "confirm_required",
			i18n.M("api.bulk_force_confirm"))
		return
	}
	if len(req.InstanceIDs) == 0 {
		writeError(w, http.StatusBadRequest, "empty_selection", i18n.M("api.empty_selection"))
		return
	}
	if len(req.InstanceIDs) > maxBulkSize {
		writeError(w, http.StatusBadRequest, "too_many",
			i18n.M("api.bulk_too_many", maxBulkSize))
		return
	}
	// 批量开机不会丢数据也不会断业务，其余批量动作一次波及多台机器，算危险操作。
	if action != "START" && !s.requireDangerTOTP(w, r) {
		return
	}

	verb := bulkVerb(action)
	who := s.actorOf(r)
	ids := append([]string(nil), req.InstanceIDs...)

	s.submitJob(w, jobsvc.Spec{
		Kind: jobBulkAction, Title: i18n.M("api.bulk_title", verb, len(ids)),
		Timeout: 20 * time.Minute,
	}, func(ctx context.Context, p *jobsvc.Progress) (jobsvc.Outcome, error) {
		results := make([]bulkResult, len(ids))
		var (
			wg   sync.WaitGroup
			done atomic.Int32
		)
		// 并发度压到 3：批量操作往往集中在同一个租户上，
		// 并发太高很容易把这个账号打进限流，反而拖慢所有人。
		sem := make(chan struct{}, 3)

		for i, id := range ids {
			wg.Add(1)
			go func(idx int, instanceID string) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					results[idx] = bulkResult{InstanceID: instanceID, Name: instanceID, Error: ctx.Err().Error()}
					return
				}

				entry := bulkResult{InstanceID: instanceID, Name: instanceID}
				if cached, err := s.st.GetInstance(ctx, instanceID); err == nil {
					entry.Name = cached.DisplayName
				}

				if _, err := s.instances.Action(ctx, instanceID, action); errors.Is(err, store.ErrNotFound) {
					entry.Error = i18n.M("api.instance_not_found")
					p.Step(i18n.M("api.bulk.failed_step", entry.Name, entry.Error))
				} else if err != nil {
					entry.Error = errorTextOf(err)
					p.Step(i18n.M("api.bulk.failed_step", entry.Name, entry.Error))
				} else {
					entry.OK = true
					p.Step(i18n.M("api.bulk.submitted_step", entry.Name, verb))
				}
				results[idx] = entry
				p.Set(int(done.Add(1)) * 30 / len(ids))
			}(i, id)
		}
		wg.Wait()

		succeeded := 0
		for _, res := range results {
			if res.OK {
				succeeded++
			}
		}
		s.audit(who, store.AuditEntry{
			Action: "instance_bulk_" + strings.ToLower(action),
			Target: i18n.M("api.bulk.target", len(ids)),
			Detail: i18n.M("api.bulk.detail", succeeded),
		})

		// 逐台等状态落定，进度条按台数推进。
		if succeeded > 0 {
			p.Step(i18n.M("api.step.wait_settle"))
		}
		waited := 0
		for _, res := range results {
			if !res.OK {
				continue
			}
			from := 30 + 69*waited/succeeded
			to := 30 + 69*(waited+1)/succeeded
			if inst, err := s.waitInstanceSettled(ctx, p, res.InstanceID, from, to, 0); err != nil {
				return jobsvc.Outcome{}, err
			} else if inst != nil {
				p.Step(res.Name + "：" + inst.LifecycleState)
			}
			waited++
		}

		out := jobsvc.Outcome{
			Summary: i18n.M("api.bulk.summary", succeeded, len(ids)-succeeded),
			Result: map[string]any{
				"results":   results,
				"succeeded": succeeded,
				"failed":    len(ids) - succeeded,
			},
		}
		if succeeded == 0 {
			return out, i18n.Err("api.bulk.all_failed", len(ids), verb)
		}
		return out, nil
	})
}

// bulkVerb 是批量操作在任务标题里的说法。
func bulkVerb(action string) string {
	switch action {
	case ociclient.ActionStart:
		return i18n.M("api.verb.start")
	case ociclient.ActionStop:
		return i18n.M("api.verb.force_stop")
	case ociclient.ActionReset:
		return i18n.M("api.verb.force_reboot")
	case ociclient.ActionSoftReset:
		return i18n.M("api.verb.reboot")
	default:
		return i18n.M("api.verb.stop")
	}
}

func errorTextOf(err error) string {
	if apiErr, ok := ociclient.AsAPIError(err); ok {
		if apiErr.Code != "" {
			return apiErr.Code + " · " + apiErr.Message
		}
		return apiErr.Message
	}
	return err.Error()
}
