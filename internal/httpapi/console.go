package httpapi

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"ocicore/internal/i18n"
	"ocicore/internal/ociclient"
	"ocicore/internal/store"
)

type consoleRequest struct {
	/** SSH 公钥。Oracle 用它鉴权，只有持有对应私钥的人才连得上控制台。 */
	PublicKey string `json:"publicKey"`
}

// handleCreateConsole 为实例建立串行控制台连接。
//
// 本工具不代管任何 SSH 私钥：公钥由用户提交，返回的连接命令也由用户
// 在自己的终端里执行。面板只负责把 Oracle 那套繁琐的连接串拼好。
func (s *Server) handleCreateConsole(w http.ResponseWriter, r *http.Request) {
	inst, err := s.st.GetInstance(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}

	var req consoleRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	key := strings.TrimSpace(req.PublicKey)
	if key == "" {
		writeError(w, http.StatusBadRequest, "missing_key",
			i18n.M("api.console.need_key"))
		return
	}
	if !strings.HasPrefix(key, "ssh-") && !strings.HasPrefix(key, "ecdsa-") {
		writeError(w, http.StatusBadRequest, "invalid_key",
			i18n.M("api.console.not_ssh_key"))
		return
	}
	// Oracle 的串行控制台只接受 RSA。
	//
	// 提前拦下来是为了给一句能照着做的话——直接发过去的话，Oracle 回的是
	// Invalid ssh public key type "ssh-ed25519"，用户既不知道该换成什么，
	// 也不知道这个限制只针对控制台（实例登录用的密钥没有这个限制）。
	if !strings.HasPrefix(key, "ssh-rsa") {
		writeError(w, http.StatusBadRequest, "console_needs_rsa",
			i18n.M("api.console.rsa_only"))
		return
	}

	client, acc, err := s.conns.ForID(r.Context(), inst.AccountID)
	if err != nil {
		writeError(w, http.StatusBadGateway, "credentials", err.Error())
		return
	}

	// 一台实例只能有一个活跃的控制台连接，否则 Oracle 会返回 409 而用户完全
	// 不知道发生了什么。已有连接时：
	//   - 公钥一致就直接复用；
	//   - 公钥不一致就删掉旧的再建。先前一律复用，换了公钥的人拿到的仍是绑着
	//     旧公钥的连接，照着命令连只会 Permission denied，界面上看不出原因。
	replaced := false
	existing, err := client.ListConsoleConnections(r.Context(), inst.Region, acc.CompartmentOCID, inst.ID)
	if err == nil {
		want := sshKeyMD5Fingerprint(key)
		for i := range existing {
			if existing[i].LifecycleState != "ACTIVE" {
				continue
			}
			if want == "" || strings.EqualFold(existing[i].Fingerprint, want) {
				writeJSON(w, http.StatusOK, consoleResponse(&existing[i]))
				return
			}
			// 旧连接删除轮询最多等待 60s，适当延长响应写截止时间，防止 http.Server.WriteTimeout 抢先断连。
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(75 * time.Second))
			if err := s.replaceConsoleConnection(r.Context(), client, inst.Region, acc.CompartmentOCID,
				inst.ID, existing[i].ID); err != nil {
				writeError(w, http.StatusBadGateway, "console_replace",
					i18n.M("api.console.replace_failed", shortOCIError(err)))
				return
			}
			replaced = true
			break
		}
	}

	conn, err := client.CreateConsoleConnection(r.Context(), inst.Region, acc.CompartmentOCID, inst.ID, key)
	if err != nil {
		writeOCIError(w, err)
		return
	}
	if s.resources != nil {
		s.resources.invalidate(inst.AccountID)
	}

	user := userFrom(r.Context())
	detail := ""
	if replaced {
		detail = i18n.M("api.console.replaced_old")
	}
	_ = s.st.Audit(r.Context(), store.AuditEntry{
		UserID: user.ID, Action: "console_create", AccountID: inst.AccountID,
		Target: inst.DisplayName, Detail: detail, IP: s.clientIP(r),
	})
	resp := consoleResponse(conn)
	if replaced {
		resp["replaced"] = true
	}
	writeJSON(w, http.StatusOK, resp)
}

// sshKeyMD5Fingerprint 按 OCI 控制台连接记录的格式（ssh-keygen -E md5 的
// aa:bb:… 形式）计算 OpenSSH 公钥的指纹。解析不了时返回空串，调用方应当
// 退回「直接复用」，宁可多复用一次也不要误删别人的连接。
func sshKeyMD5Fingerprint(publicKey string) string {
	fields := strings.Fields(publicKey)
	if len(fields) < 2 {
		return ""
	}
	blob, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		return ""
	}
	sum := md5.Sum(blob)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = hex.EncodeToString([]byte{b})
	}
	return strings.Join(parts, ":")
}

// replaceConsoleConnection 删除旧连接并等它真正消失。
//
// 删除是异步的：连接会先停在 DELETING，这期间再建新连接 Oracle 仍会回 409。
func (s *Server) replaceConsoleConnection(ctx context.Context, client *ociclient.Client,
	region, compartment, instanceID, connID string) error {

	if err := client.DeleteConsoleConnection(ctx, region, connID); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	for {
		conns, err := client.ListConsoleConnections(ctx, region, compartment, instanceID)
		if err == nil {
			busy := false
			for _, c := range conns {
				if c.ID == connID && c.LifecycleState != "DELETED" {
					busy = true
				}
			}
			if !busy {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return i18n.Err("api.console.wait_delete")
		case <-time.After(3 * time.Second):
		}
	}
}

func consoleResponse(conn *ociclient.InstanceConsoleConnection) map[string]any {
	return map[string]any{
		"id":                   conn.ID,
		"instanceId":           conn.InstanceID,
		"lifecycleState":       conn.LifecycleState,
		"serialConsoleCommand": conn.ConnectionString,
		"vncConsoleCommand":    conn.VncConnectionString,
		// Oracle 返回的命令串里没有 -i，它假设你的默认密钥就是注册的那把。
		// 而控制台要求 RSA，多数人的默认密钥是 ed25519——照抄必然失败，
		// 且失败信息是代理主机的 Permission denied，看起来像控制台本身的问题。
		"notice": i18n.M("api.console.notice"),
		// 两层 ssh 都要显式 -i：只给外层加，内层的 ProxyCommand 仍然会拿默认密钥
		// 去试，然后被拒。写进 ~/.ssh/config 比每次记着加两个 -i 靠谱。
		"keyHint": i18n.M("api.console.key_hint"),
	}
}
