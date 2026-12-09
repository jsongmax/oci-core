package httpapi

import (
	"context"
	"net/http"
	"strings"

	"ocicore/internal/i18n"
	"ocicore/internal/ociclient"
	"ocicore/internal/store"
)

// ---- 引导卷与数据盘分离/挂载（救援模式）----

func (s *Server) handleDetachBootVolume(w http.ResponseWriter, r *http.Request) {
	client, acc, region, ok := s.resolveTarget(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	attachmentID := strings.TrimSpace(q.Get("attachmentId"))
	if attachmentID == "" {
		writeError(w, http.StatusBadRequest, "missing_attachment", i18n.M("api.missing_attachment"))
		return
	}

	instanceID := strings.TrimSpace(q.Get("instanceId"))
	if instanceID == "" {
		instanceID = s.findBootAttachmentInstance(r.Context(), client, acc, region, q.Get("availabilityDomain"), attachmentID)
	}
	if instanceID != "" {
		unlockInst, ok := s.acquireInstanceLock(w, r.Context(), instanceID)
		if !ok {
			return
		}
		defer unlockInst()
	}
	unlockAtt, ok := s.acquireInstanceLock(w, r.Context(), "boot-att:"+attachmentID)
	if !ok {
		return
	}
	defer unlockAtt()

	if err := client.DetachBootVolume(r.Context(), region, attachmentID); err != nil {
		writeOCIError(w, err)
		return
	}
	if s.resources != nil {
		s.resources.invalidate(acc.ID)
	}

	user := userFrom(r.Context())
	_ = s.st.Audit(r.Context(), store.AuditEntry{
		UserID: user.ID, Action: "boot_volume_detach",
		AccountID: acc.ID, Target: attachmentID, IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"notice": i18n.M("api.boot_detached"),
	})
}

func (s *Server) handleAttachBootVolume(w http.ResponseWriter, r *http.Request) {
	client, acc, region, ok := s.resolveTarget(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	instanceID := strings.TrimSpace(q.Get("instanceId"))
	bootVolumeID := strings.TrimSpace(q.Get("bootVolumeId"))
	if instanceID == "" || bootVolumeID == "" {
		writeError(w, http.StatusBadRequest, "missing_params",
			i18n.M("api.need_instance_boot"))
		return
	}

	unlock, ok := s.acquireInstanceLock(w, r.Context(), instanceID)
	if !ok {
		return
	}
	defer unlock()

	attachment, err := client.AttachBootVolume(r.Context(), region, instanceID, bootVolumeID, "")
	if err != nil {
		writeOCIError(w, err)
		return
	}
	if s.resources != nil {
		s.resources.invalidate(acc.ID)
	}

	user := userFrom(r.Context())
	_ = s.st.Audit(r.Context(), store.AuditEntry{
		UserID: user.ID, Action: "boot_volume_attach",
		AccountID: acc.ID, Target: instanceID,
		Detail: bootVolumeID, IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "attachment": attachment})
}

// handleAttachVolume 把一块卷挂到实例上当数据盘。
//
// 救援流程的中间一环：坏机器的引导卷分离之后，挂到一台能 SSH 的机器上，
// mount 起来改里面的文件（补 authorized_keys、还原 fstab……），再挂回去。
// 没有这个接口的话这一步只能去 Oracle 控制台点，救援模式就是半截的。
func (s *Server) handleAttachVolume(w http.ResponseWriter, r *http.Request) {
	client, acc, region, ok := s.resolveTarget(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	instanceID := strings.TrimSpace(q.Get("instanceId"))
	volumeID := strings.TrimSpace(q.Get("volumeId"))
	if instanceID == "" || volumeID == "" {
		writeError(w, http.StatusBadRequest, "missing_params",
			i18n.M("api.need_instance_volume"))
		return
	}

	unlock, ok := s.acquireInstanceLock(w, r.Context(), instanceID)
	if !ok {
		return
	}
	defer unlock()

	// 只允许半虚拟化。iSCSI 挂完还要在客机里跑 iscsiadm 才看得到设备，
	// 而面板没法替用户跑那串命令，给了选项只会让人挂上之后发现 lsblk 里什么都没有。
	attachment, err := client.AttachVolume(r.Context(), region, instanceID, volumeID,
		q.Get("displayName"), ociclient.AttachmentTypeParavirtualized)
	if err != nil {
		writeOCIError(w, err)
		return
	}
	if s.resources != nil {
		s.resources.invalidate(acc.ID)
	}

	user := userFrom(r.Context())
	_ = s.st.Audit(r.Context(), store.AuditEntry{
		UserID: user.ID, Action: "volume_attach",
		AccountID: acc.ID, Target: instanceID,
		Detail: volumeID, IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"attachment": attachment,
		"notice":     i18n.M("api.attached_as_data"),
	})
}

// handleDetachVolume 分离数据盘挂载。
func (s *Server) handleDetachVolume(w http.ResponseWriter, r *http.Request) {
	client, acc, region, ok := s.resolveTarget(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	attachmentID := strings.TrimSpace(q.Get("attachmentId"))
	if attachmentID == "" {
		writeError(w, http.StatusBadRequest, "missing_attachment", i18n.M("api.missing_attachment"))
		return
	}

	instanceID := strings.TrimSpace(q.Get("instanceId"))
	if instanceID == "" {
		instanceID = findVolumeAttachmentInstance(r.Context(), client, acc.CompartmentOCID, region, attachmentID)
	}
	if instanceID != "" {
		unlockInst, ok := s.acquireInstanceLock(w, r.Context(), instanceID)
		if !ok {
			return
		}
		defer unlockInst()
	}
	unlockAtt, ok := s.acquireInstanceLock(w, r.Context(), "vol-att:"+attachmentID)
	if !ok {
		return
	}
	defer unlockAtt()

	if err := client.DetachVolume(r.Context(), region, attachmentID); err != nil {
		writeOCIError(w, err)
		return
	}
	if s.resources != nil {
		s.resources.invalidate(acc.ID)
	}

	user := userFrom(r.Context())
	_ = s.st.Audit(r.Context(), store.AuditEntry{
		UserID: user.ID, Action: "volume_detach",
		AccountID: acc.ID, Target: attachmentID, IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"notice": i18n.M("api.data_detached"),
	})
}

func findVolumeAttachmentInstance(ctx context.Context, client *ociclient.Client, compartmentID, region, attachmentID string) string {
	atts, err := client.ListVolumeAttachments(ctx, region, compartmentID, "")
	if err != nil {
		return ""
	}
	for i := range atts {
		if atts[i].ID == attachmentID {
			return atts[i].InstanceID
		}
	}
	return ""
}

func (s *Server) findBootAttachmentInstance(ctx context.Context, client *ociclient.Client, acc *store.Account, region, adHint, attachmentID string) string {
	var ads []string
	if ad := strings.TrimSpace(adHint); ad != "" {
		ads = []string{ad}
	} else if s.st != nil {
		if insts, err := s.st.ListInstances(ctx, store.InstanceFilter{
			AccountIDs: []string{acc.ID},
			Regions:    []string{region},
		}); err == nil {
			seen := make(map[string]bool, len(insts))
			for i := range insts {
				if ad := strings.TrimSpace(insts[i].AvailabilityDomain); ad != "" && !seen[ad] {
					seen[ad] = true
					ads = append(ads, ad)
				}
			}
		}
	}
	for _, ad := range ads {
		atts, err := client.ListBootVolumeAttachments(ctx, region, acc.CompartmentOCID, ad, "")
		if err != nil {
			continue
		}
		for i := range atts {
			if atts[i].ID == attachmentID {
				return atts[i].InstanceID
			}
		}
	}
	return ""
}
