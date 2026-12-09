package ociconn

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ocicore/internal/cryptobox"
	"ocicore/internal/i18n"
	"ocicore/internal/netguard"
	"ocicore/internal/ociclient"
	"ocicore/internal/proxypool"
	"ocicore/internal/store"
)

func newTestFactory(t *testing.T) (*store.Store, *Factory) {
	t.Helper()
	key := make([]byte, cryptobox.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	box, err := cryptobox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "conn.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, New(st)
}

func createTestAccount(t *testing.T, st *store.Store, code string) *store.Account {
	t.Helper()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey),
	})
	acc, err := st.CreateAccount(context.Background(), store.NewAccount{
		Alias:         code,
		Code:          code,
		TenancyOCID:   "ocid1.tenancy.oc1..aaaa" + strings.ToLower(code),
		UserOCID:      "ocid1.user.oc1..aaaauser",
		Fingerprint:   ociclient.FingerprintOf(&rsaKey.PublicKey),
		PrivateKeyPEM: string(keyPEM),
		DefaultRegion: "ap-tokyo-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return acc
}

func TestFactoryFailsClosedWhenProxyDisabled(t *testing.T) {
	st, factory := newTestFactory(t)
	ctx := context.Background()

	acc := createTestAccount(t, st, "TYO")
	p, err := st.CreateProxy(ctx, proxypool.Parsed{
		Scheme: "http", Host: "127.0.0.1", Port: 8888, Label: "local-proxy",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.BindProxy(ctx, acc.ID, p.ID); err != nil {
		t.Fatal(err)
	}
	acc, err = st.GetAccount(ctx, acc.ID)
	if err != nil {
		t.Fatal(err)
	}

	// 代理启用时建连并写入缓存。
	c1, err := factory.For(ctx, acc)
	if err != nil || c1 == nil {
		t.Fatalf("代理启用时建连应成功: %v", err)
	}

	// 同一秒内停用代理：无论用旧的 acc 结构体调 For，还是按 ID 调 ForID，
	// 都必须立即使缓存失效并失败关闭，绝不复用旧连接或静默回落直连。
	off := false
	if _, err := st.UpdateProxy(ctx, p.ID, store.ProxyUpdate{Enabled: &off}); err != nil {
		t.Fatal(err)
	}

	if _, err := factory.For(ctx, acc); !errors.Is(err, store.ErrProxyDisabled) {
		t.Fatalf("For(staleAcc) 在代理停用后必须返回 ErrProxyDisabled，实际 %v", err)
	}
	if _, _, err := factory.ForID(ctx, acc.ID); !errors.Is(err, store.ErrProxyDisabled) {
		t.Fatalf("ForID 在代理停用后必须返回 ErrProxyDisabled，实际 %v", err)
	} else if rendered := i18n.Render(i18n.ZH, err.Error()); !strings.Contains(rendered, i18n.T(i18n.ZH, "conn.proxy_disabled", acc.Alias)) {
		t.Errorf("渲染后的错误文本应包含代理已停用提示，实际 %q", rendered)
	}

	// 重新启用代理后应能恢复建连。
	on := true
	if _, err := st.UpdateProxy(ctx, p.ID, store.ProxyUpdate{Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	c2, _, err := factory.ForID(ctx, acc.ID)
	if err != nil || c2 == nil {
		t.Fatalf("代理重新启用后 ForID 应恢复成功: %v", err)
	}
	if c2 == c1 {
		t.Error("代理重启用后应重建客户端实例而非返回已淘汰的旧指针")
	}
}

func TestFactoryCoalescesConcurrentBuilds(t *testing.T) {
	st, factory := newTestFactory(t)
	acc := createTestAccount(t, st, "TYO")

	var builds atomic.Int32
	factory.onBuild = func(string) {
		builds.Add(1)
		time.Sleep(30 * time.Millisecond)
	}

	const workers = 16
	clients := make([]*ociclient.Client, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			clients[idx], errs[idx] = factory.For(context.Background(), acc)
		}(i)
	}
	close(start)
	wg.Wait()

	if got := builds.Load(); got != 1 {
		t.Fatalf("16 路并发冷启动建连应单飞合并为 1 次 build，实际 %d 次", got)
	}
	for i := 0; i < workers; i++ {
		if errs[i] != nil || clients[i] == nil {
			t.Fatalf("worker %d 建连失败: client=%v err=%v", i, clients[i], errs[i])
		}
		if clients[i] != clients[0] {
			t.Errorf("worker %d 拿到的客户端指针与 worker 0 不一致，租户级并发闸未共享", i)
		}
	}
}

func TestFactoryNeverCachesDeletedOrRotatedAccountDuringBuild(t *testing.T) {
	t.Run("建连期间账号被删绝不重新塞回缓存", func(t *testing.T) {
		st, factory := newTestFactory(t)
		acc := createTestAccount(t, st, "DEL")

		inBuild := make(chan struct{})
		proceed := make(chan struct{})
		factory.onBuild = func(string) {
			close(inBuild)
			<-proceed
		}

		var gotErr error
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, gotErr = factory.For(context.Background(), acc)
		}()

		<-inBuild
		if err := st.DeleteAccount(context.Background(), acc.ID); err != nil {
			t.Fatal(err)
		}
		factory.Invalidate(acc.ID)
		close(proceed)
		<-done

		if !errors.Is(gotErr, store.ErrNotFound) {
			t.Fatalf("建连期间账号被删除应返回 store.ErrNotFound，实际 %v", gotErr)
		}
		factory.mu.RLock()
		_, cached := factory.cache[acc.ID]
		factory.mu.RUnlock()
		if cached {
			t.Fatal("已删除账号被在途 build 重新塞回了缓存")
		}
	})

	t.Run("建连期间账号轮换绝不把旧身份写进缓存", func(t *testing.T) {
		st, factory := newTestFactory(t)
		acc := createTestAccount(t, st, "ROT")

		inBuild := make(chan struct{})
		proceed := make(chan struct{})
		var once sync.Once
		factory.onBuild = func(string) {
			once.Do(func() {
				close(inBuild)
				<-proceed
			})
		}

		var gotClient *ociclient.Client
		var gotErr error
		done := make(chan struct{})
		go func() {
			defer close(done)
			gotClient, gotErr = factory.For(context.Background(), acc)
		}()

		<-inBuild
		// 推进 updated_at 并更换 UserOCID，模拟并发轮换凭据。
		newUser := "ocid1.user.oc1..aaaaarotateduser"
		if _, err := st.UpdateAccount(context.Background(), acc.ID, store.AccountUpdate{UserOCID: &newUser}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB().Exec(`UPDATE accounts SET updated_at = updated_at + 5 WHERE id = ?`, acc.ID); err != nil {
			t.Fatal(err)
		}
		factory.Invalidate(acc.ID)
		close(proceed)
		<-done

		if gotErr != nil || gotClient == nil {
			t.Fatalf("轮换期间在途建连应平滑重建成功，实际 client=%v err=%v", gotClient, gotErr)
		}
		if gotClient.UserOCID() != newUser {
			t.Errorf("在途建连应返回轮换后的新身份 %q，实际 %q", newUser, gotClient.UserOCID())
		}
		after, _, err := factory.ForID(context.Background(), acc.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.UserOCID() != newUser {
			t.Errorf("缓存中的客户端身份应为 %q，实际 %q", newUser, after.UserOCID())
		}
	})
}

func TestFactoryProxyGuardBlocksIMDSAndPrivateProxy(t *testing.T) {
	st, _ := newTestFactory(t)
	ctx := context.Background()

	// 1. 绑定指向云元数据的代理：即使 allowPrivate=true 也必须在拨号前拦截。
	accIMDS := createTestAccount(t, st, "IMD")
	pIMDS, err := st.CreateProxy(ctx, proxypool.Parsed{
		Scheme: "http", Host: "169.254.169.254", Port: 80, Label: "imds",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.BindProxy(ctx, accIMDS.ID, pIMDS.ID); err != nil {
		t.Fatal(err)
	}
	permissive := New(st, WithProxyGuard(true, nil))
	imdsClient, _, err := permissive.ForID(ctx, accIMDS.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := imdsClient.GetCurrentUser(ctx); !errors.Is(err, netguard.ErrEgressBlocked) {
		t.Fatalf("169.254.169.254 代理拨号必须触发 ErrEgressBlocked，实际 %v", err)
	}

	// 2. 禁止私网代理时，绑定回环代理不得触达监听器。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var accepted atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = conn.Close()
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	accLoop := createTestAccount(t, st, "LOP")
	pLoop, err := st.CreateProxy(ctx, proxypool.Parsed{
		Scheme: "http", Host: host, Port: port, Label: "loop",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.BindProxy(ctx, accLoop.ID, pLoop.ID); err != nil {
		t.Fatal(err)
	}

	strict := New(st, WithProxyGuard(false, nil))
	loopClient, _, err := strict.ForID(ctx, accLoop.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loopClient.GetCurrentUser(ctx); !errors.Is(err, netguard.ErrEgressBlocked) {
		t.Fatalf("禁止私网代理时回环代理拨号必须触发 ErrEgressBlocked，实际 %v", err)
	}
	if accepted.Load() != 0 {
		t.Errorf("回环监听器不应收到连接，实际 %d 次", accepted.Load())
	}
}
