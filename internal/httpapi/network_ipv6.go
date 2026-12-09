package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"ocicore/internal/i18n"
	"ocicore/internal/jobsvc"
	"ocicore/internal/netsvc"
	"ocicore/internal/ociclient"
	"ocicore/internal/store"
)

// handleEnableIPv6 为实例分配 IPv6 地址。要依次给 VCN、子网开前缀再分配地址，
// 放到后台任务里跑。完成后通过 RefreshNetwork 全量回读，避免多 IPv6 网卡被截断为单个地址。
func (s *Server) handleEnableIPv6(w http.ResponseWriter, r *http.Request) {
	inst, err := s.st.GetInstance(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if inst.VnicID == "" || inst.SubnetID == "" {
		writeError(w, http.StatusBadRequest, "no_vnic",
			i18n.M("api.no_net_synced"))
		return
	}

	client, _, err := s.conns.ForID(r.Context(), inst.AccountID)
	if err != nil {
		writeError(w, http.StatusBadGateway, "credentials", err.Error())
		return
	}
	who := s.actorOf(r)

	s.submitJob(w, jobsvc.Spec{
		Kind: jobEnableIPv6, Title: i18n.M("api.enable_v6_title", inst.DisplayName),
		AccountID: inst.AccountID, InstanceID: inst.ID, Timeout: 3 * time.Minute,
	}, func(ctx context.Context, p *jobsvc.Progress) (jobsvc.Outcome, error) {
		p.Step(i18n.M("api.step.enable_v6"))
		result, err := netsvc.EnableIPv6(ctx, client, inst.Region, inst.VnicID, inst.SubnetID)
		if err != nil {
			return jobsvc.Outcome{}, err
		}
		for _, step := range result.Steps {
			p.Step(step)
		}

		refreshed := false
		if s.instances != nil {
			if err := s.instances.RefreshNetwork(ctx, inst.ID); err == nil {
				refreshed = true
			}
		}
		if !refreshed && result.Address != "" {
			if fresh, err := s.st.GetInstance(ctx, inst.ID); err == nil {
				fresh.IPv6 = mergeCSVAddress(fresh.IPv6, result.Address)
				if err := s.st.UpsertInstance(ctx, *fresh); err == nil && s.instances != nil {
					s.instances.Bus().Publish(instanceUpdatedEvent(fresh))
				}
			}
		}

		s.audit(who, store.AuditEntry{
			Action: "instance_enable_ipv6", AccountID: inst.AccountID,
			Target: inst.DisplayName, Detail: result.Address,
		})
		return jobsvc.Outcome{Summary: i18n.M("api.v6_assigned", result.Address), Result: result}, nil
	})
}

func mergeCSVAddress(existingCSV, addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return existingCSV
	}
	items := splitCSV(existingCSV)
	for _, cur := range items {
		if strings.EqualFold(cur, addr) {
			return strings.Join(items, ",")
		}
	}
	items = append(items, addr)
	return strings.Join(items, ",")
}

// handleAddIPv6 给实例的某张网卡（主网卡或附属网卡）再分配一个 IPv6 地址。
//
// 与 enable-ipv6 不同，网卡已有地址时照样新分配一个。子网、VCN 没开通 IPv6 时
// 一并开通——VCN 开通后关不掉，所以和 enable-ipv6 一样走 danger。
func (s *Server) handleAddIPv6(w http.ResponseWriter, r *http.Request) {
	inst, err := s.st.GetInstance(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	vnicID := r.PathValue("vnicId")
	client, acc, err := s.conns.ForID(r.Context(), inst.AccountID)
	if err != nil {
		writeError(w, http.StatusBadGateway, "credentials", err.Error())
		return
	}
	who := s.actorOf(r)

	s.submitJob(w, jobsvc.Spec{
		Kind: jobAddIPv6, Title: i18n.M("api.add_v6_title", inst.DisplayName),
		AccountID: inst.AccountID, InstanceID: inst.ID, Timeout: 3 * time.Minute,
	}, func(ctx context.Context, p *jobsvc.Progress) (jobsvc.Outcome, error) {
		p.Step(i18n.M("api.step.check_vnic"))
		vnic, err := findInstanceVnic(ctx, client, inst, acc.CompartmentOCID, vnicID)
		if err != nil {
			return jobsvc.Outcome{}, err
		}
		p.Set(20)
		p.Step(i18n.M("api.step.add_v6"))
		result, err := netsvc.AddIPv6(ctx, client, inst.Region, vnic.ID, vnic.SubnetID)
		if err != nil {
			return jobsvc.Outcome{}, err
		}
		for _, step := range result.Steps {
			p.Step(step)
		}
		if s.instances != nil {
			_ = s.instances.RefreshNetwork(ctx, inst.ID)
		}

		s.audit(who, store.AuditEntry{
			Action: "instance_add_ipv6", AccountID: inst.AccountID,
			Target: inst.DisplayName, Detail: vnicLabel(vnic) + " · " + result.Address,
		})
		return jobsvc.Outcome{Summary: i18n.M("api.v6_assigned", result.Address), Result: result}, nil
	})
}

// handleRemoveIPv6 删除实例网卡上的一个 IPv6 地址。主网卡、附属网卡都可以。
//
// 查询参数：address、confirm=true。删除后这个地址可能被分给别的实例，
// 走 danger 与开启 IPv6 对称。
func (s *Server) handleRemoveIPv6(w http.ResponseWriter, r *http.Request) {
	inst, err := s.st.GetInstance(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	address := strings.TrimSpace(r.URL.Query().Get("address"))
	if address == "" {
		writeError(w, http.StatusBadRequest, "missing_address", i18n.M("api.missing_address"))
		return
	}
	if r.URL.Query().Get("confirm") != "true" {
		writeError(w, http.StatusBadRequest, "confirm_required",
			i18n.M("api.v6_remove_confirm"))
		return
	}
	client, acc, err := s.conns.ForID(r.Context(), inst.AccountID)
	if err != nil {
		writeError(w, http.StatusBadGateway, "credentials", err.Error())
		return
	}
	who := s.actorOf(r)

	s.submitJob(w, jobsvc.Spec{
		Kind: jobRemoveIPv6, Title: i18n.M("api.remove_v6_title", inst.DisplayName),
		AccountID: inst.AccountID, InstanceID: inst.ID, Timeout: 2 * time.Minute,
	}, func(ctx context.Context, p *jobsvc.Progress) (jobsvc.Outcome, error) {
		p.Step(i18n.M("api.step.find_v6", address))
		atts, err := client.ListVnicAttachments(ctx, inst.Region, acc.CompartmentOCID, inst.ID)
		if err != nil {
			return jobsvc.Outcome{}, err
		}
		var target *ociclient.Ipv6
		for _, a := range atts {
			if a.LifecycleState != "ATTACHED" {
				continue
			}
			v6s, err := client.ListIpv6s(ctx, inst.Region, a.VnicID)
			if err != nil {
				return jobsvc.Outcome{}, err
			}
			for i := range v6s {
				if strings.EqualFold(v6s[i].IPAddress, address) {
					target = &v6s[i]
				}
			}
		}
		if target == nil {
			return jobsvc.Outcome{}, i18n.Err("api.v6_not_found", address)
		}

		p.Step(i18n.M("api.step.delete_v6"))
		if err := client.DeleteIpv6(ctx, inst.Region, target.ID); err != nil {
			return jobsvc.Outcome{}, err
		}
		p.Step(i18n.M("api.step.refresh_net"))
		if s.instances != nil {
			_ = s.instances.RefreshNetwork(ctx, inst.ID)
		}

		s.audit(who, store.AuditEntry{
			Action: "instance_remove_ipv6", AccountID: inst.AccountID,
			Target: inst.DisplayName, Detail: address,
		})
		return jobsvc.Outcome{Summary: i18n.M("api.v6_removed", address)}, nil
	})
}
