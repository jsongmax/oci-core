package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"ocicore/internal/i18n"
	"ocicore/internal/instancesvc"
	"ocicore/internal/jobsvc"
	"ocicore/internal/notify"
	"ocicore/internal/ociclient"
	"ocicore/internal/store"
)

// findInstanceVnic 确认网卡确实挂在这台实例上并取回它。
//
// 网卡 OCID 来自客户端，不校验的话，凭一个 OCID 就能改同账号里别的实例的地址。
func findInstanceVnic(ctx context.Context, client *ociclient.Client, inst *store.Instance,
	compartmentID, vnicID string) (*ociclient.Vnic, error) {
	atts, err := client.ListVnicAttachments(ctx, inst.Region, compartmentID, inst.ID)
	if err != nil {
		return nil, err
	}
	for _, a := range atts {
		if a.VnicID == vnicID && a.LifecycleState == "ATTACHED" {
			return client.GetVnic(ctx, inst.Region, vnicID)
		}
	}
	return nil, i18n.Err("api.vnic_not_on_instance")
}

// vnicLabel 是审计与任务里称呼一张网卡的方式。
func vnicLabel(v *ociclient.Vnic) string {
	kind := i18n.M("api.secondary_vnic")
	if v.IsPrimary {
		kind = i18n.M("api.primary_vnic")
	}
	if v.DisplayName != "" {
		return i18n.M("api.vnic_named", kind, v.DisplayName)
	}
	return kind
}

// vnicSettleTimeout 比 instancesvc 里等网卡落定的上限略长，让那边先给出结论。
const vnicSettleTimeout = 5 * time.Minute

// vnicSettlePollInterval 供单测调小轮询间隔。
var vnicSettlePollInterval = 2 * time.Second

// waitVnicSettled 直接按 ctx 轮询 OCI 的网卡挂载关系状态并在落定后刷新实例网络缓存，
// 避免依赖慢消费者会丢帧的 UI 事件总线。
func (s *Server) waitVnicSettled(ctx context.Context, instanceID, attachmentID, want string) (string, error) {
	pollCtx, cancel := context.WithTimeout(ctx, vnicSettleTimeout)
	defer cancel()

	ticker := time.NewTicker(vnicSettlePollInterval)
	defer ticker.Stop()

	for {
		cached, err := s.st.GetInstance(pollCtx, instanceID)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if pollCtx.Err() != nil {
				return "", i18n.Err("api.vnic_wait_timeout")
			}
			return "", err
		}
		client, _, err := s.conns.ForID(pollCtx, cached.AccountID)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if pollCtx.Err() != nil {
				return "", i18n.Err("api.vnic_wait_timeout")
			}
			return "", err
		}

		att, err := client.GetVnicAttachment(pollCtx, cached.Region, attachmentID)
		if err != nil {
			if apiErr, ok := ociclient.AsAPIError(err); ok && apiErr.StatusCode == http.StatusNotFound {
				if s.instances != nil {
					_ = s.instances.RefreshNetwork(pollCtx, instanceID)
				}
				if want == "DETACHED" {
					return "DETACHED", nil
				}
				return "FAILED", nil
			}
		} else if att != nil {
			switch att.LifecycleState {
			case want:
				if s.instances != nil {
					_ = s.instances.RefreshNetwork(pollCtx, instanceID)
				}
				return want, nil
			case "DETACHED":
				if s.instances != nil {
					_ = s.instances.RefreshNetwork(pollCtx, instanceID)
				}
				return "FAILED", nil
			}
		}

		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-pollCtx.Done():
			return "", i18n.Err("api.vnic_wait_timeout")
		case <-ticker.C:
		}
	}
}

// handleAttachVnic 为实例添加附属网卡。校验子网、开通 IPv6、挂载、等落定都在后台任务里。
func (s *Server) handleAttachVnic(w http.ResponseWriter, r *http.Request) {
	var req instancesvc.AttachVnicRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.SubnetID) == "" {
		writeError(w, http.StatusBadRequest, "invalid_input", i18n.M("api.choose_subnet"))
		return
	}
	inst, err := s.st.GetInstance(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	who := s.actorOf(r)

	s.submitJob(w, jobsvc.Spec{
		Kind: jobAttachVnic, Title: i18n.M("api.attach_vnic_title", inst.DisplayName),
		AccountID: inst.AccountID, InstanceID: inst.ID, Timeout: 8 * time.Minute,
	}, func(ctx context.Context, p *jobsvc.Progress) (jobsvc.Outcome, error) {
		p.Step(i18n.M("api.step.check_vnic_limit"))
		_, result, err := s.instances.AttachVnic(ctx, inst.ID, req)
		if err != nil {
			return jobsvc.Outcome{}, err
		}
		for _, warn := range result.Warnings {
			p.Step("⚠ " + warn)
		}

		detail := i18n.M("api.detail.subnet", req.SubnetID)
		if req.AssignPublicIP {
			detail += i18n.M("api.detail.with_v4")
		}
		if req.AssignIPv6 {
			detail += i18n.M("api.detail.with_v6")
		}
		s.audit(who, store.AuditEntry{
			Action: "instance_attach_vnic", AccountID: inst.AccountID,
			Target: inst.DisplayName, Detail: detail,
		})

		p.Step(i18n.M("api.step.attach_wait"))
		p.Set(40)
		state, err := s.waitVnicSettled(ctx, inst.ID, result.AttachmentID, "ATTACHED")
		if err != nil {
			return jobsvc.Outcome{Result: result}, err
		}
		if s.resources != nil {
			s.resources.invalidate(inst.AccountID)
		}
		result.State = state
		if state != "ATTACHED" {
			return jobsvc.Outcome{Result: result}, i18n.Err("api.vnic_not_attached", state)
		}
		return jobsvc.Outcome{Summary: i18n.M("api.vnic_attached"), Result: result}, nil
	})
}

// handleDetachVnic 分离一张附属网卡。网卡上的临时公网 IP 随之释放，是 L2 级操作。
func (s *Server) handleDetachVnic(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("confirm") != "true" {
		writeJSON(w, http.StatusBadRequest, errorBody{
			Code:    "confirm_required",
			Message: i18n.M("api.detach_confirm"),
		})
		return
	}
	inst, err := s.st.GetInstance(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	attachmentID := r.PathValue("attachmentId")
	who := s.actorOf(r)

	s.submitJob(w, jobsvc.Spec{
		Kind: jobDetachVnic, Title: i18n.M("api.detach_vnic_title", inst.DisplayName),
		AccountID: inst.AccountID, InstanceID: inst.ID, Timeout: 8 * time.Minute,
	}, func(ctx context.Context, p *jobsvc.Progress) (jobsvc.Outcome, error) {
		_, vnic, err := s.instances.DetachVnic(ctx, inst.ID, attachmentID)
		if err != nil {
			return jobsvc.Outcome{}, err
		}

		name := vnic.DisplayName
		if name == "" {
			name = vnic.ID
		}
		detail := i18n.M("api.detail.private", name, vnic.PrivateIP)
		if vnic.PublicIP != "" {
			detail += i18n.M("api.detail.public", vnic.PublicIP)
		}
		p.Step(i18n.M("api.step.detach_submitted", detail))
		p.Set(30)

		s.audit(who, store.AuditEntry{
			Action: "instance_detach_vnic", AccountID: inst.AccountID,
			Target: inst.DisplayName, Detail: detail,
		})
		fields := map[string]string{i18n.M("f.instance"): inst.DisplayName, i18n.M("f.vnic"): name, i18n.M("f.operator"): who.username}
		if vnic.PublicIP != "" {
			fields[i18n.M("f.released_ip")] = vnic.PublicIP
		}
		s.notifier.Dispatch(ctx, notify.Message{
			Event:  notify.EventDangerOperation,
			Title:  i18n.M("api.vnic_detached_title", inst.DisplayName),
			Body:   i18n.M("api.vnic_detached_body"),
			Fields: fields,
		})

		p.Step(i18n.M("api.step.detach_wait"))
		state, err := s.waitVnicSettled(ctx, inst.ID, attachmentID, "DETACHED")
		if err != nil {
			return jobsvc.Outcome{}, err
		}
		if s.resources != nil {
			s.resources.invalidate(inst.AccountID)
		}
		if state != "DETACHED" {
			return jobsvc.Outcome{}, i18n.Err("api.vnic_detach_incomplete", state)
		}
		return jobsvc.Outcome{Summary: i18n.M("api.vnic_detached", name)}, nil
	})
}
