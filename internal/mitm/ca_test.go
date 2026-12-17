package mitm

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLoadOrCreateGeneratesPersistentPair(t *testing.T) {
	dir := t.TempDir()
	ca, err := LoadOrCreate(dir)
	must(t, err)
	check(t, ca != nil, "LoadOrCreate 返回 nil")
	certPath, keyPath := CertPaths(dir)
	certPEM, err := os.ReadFile(certPath)
	must(t, err)
	keyPEM, err := os.ReadFile(keyPath)
	must(t, err)
	check(t, bytes.Equal(certPEM, ca.PEM()) && bytes.Contains(keyPEM, []byte("BEGIN EC PRIVATE KEY")), "CA PEM 或私钥格式异常")
	check(t, (ca.cert.IsCA || !ca.cert.BasicConstraintsValid) && ca.cert.Subject.CommonName == "Tongtu Local Root CA", "根证书约束或 CN 异常")
	check(t, len(ca.cert.Subject.Organization) == 1 && ca.cert.Subject.Organization[0] == "Tongtu", "根证书 O 错误")
	check(t, ca.cert.SerialNumber != nil && ca.cert.SerialNumber.Sign() > 0 && ca.cert.NotAfter.After(ca.cert.NotBefore), "根证书序列号或有效期异常")
	check(t, !ca.cert.NotAfter.Before(time.Now().Add(9*365*24*time.Hour)), "根证书有效期应不少于 9 年")
	pub, ok := ca.cert.PublicKey.(*ecdsa.PublicKey)
	check(t, ok && pub.Equal(&ca.key.PublicKey), "根证书公钥与私钥不匹配")
	again, err := LoadOrCreate(dir)
	must(t, err)
	check(t, bytes.Equal(again.PEM(), ca.PEM()) && again.Thumbprint() == ca.Thumbprint(), "重新加载应复用已有证书")
}

func TestCAThumbprintIsSHA1OfDER(t *testing.T) {
	ca, err := LoadOrCreate(t.TempDir())
	must(t, err)
	sum := sha1.Sum(ca.cert.Raw)
	want := strings.ToUpper(hex.EncodeToString(sum[:]))
	got := ca.Thumbprint()
	_, err = hex.DecodeString(got)
	check(t, got == want && len(got) == 40 && err == nil, "指纹异常")
}

func TestLeafIssuesVerifiableCertificate(t *testing.T) {
	ca, err := LoadOrCreate(t.TempDir())
	must(t, err)
	leaf, err := ca.Leaf("Example.COM.")
	must(t, err)
	check(t, len(leaf.Certificate) == 2 && bytes.Equal(leaf.Certificate[1], ca.cert.Raw) && leaf.PrivateKey != nil && leaf.Leaf != nil, "叶证书链、私钥或预解析 Leaf 异常")
	check(t, ca.CommonName() == "Tongtu Local Root CA", "CA CommonName 异常")
	cert, err := x509.ParseCertificate(leaf.Certificate[0])
	must(t, err)
	check(t, cert.Subject.CommonName == "example.com" && len(cert.DNSNames) == 1 && cert.DNSNames[0] == "example.com" && !cert.IsCA, "叶证书主体或约束异常")
	check(t, cert.KeyUsage == x509.KeyUsageDigitalSignature && len(cert.ExtKeyUsage) == 1 && cert.ExtKeyUsage[0] == x509.ExtKeyUsageServerAuth && cert.NotAfter.After(time.Now()), "叶证书用途或有效期异常")
	roots := x509.NewCertPool()
	check(t, roots.AppendCertsFromPEM(ca.PEM()), "CA PEM 无法加入证书池")
	_, err = cert.Verify(x509.VerifyOptions{Roots: roots, DNSName: "example.com"})
	must(t, err)
	cached, err := ca.Leaf("example.com")
	must(t, err)
	other, err := ca.Leaf("raw.githubusercontent.com")
	must(t, err)
	check(t, cached == leaf && other != leaf, "叶证书缓存行为异常")
}

func TestLeafRejectsEmptyHost(t *testing.T) {
	ca, err := LoadOrCreate(t.TempDir())
	must(t, err)
	for _, host := range []string{"", "   ", ".", "\t"} {
		if _, err := ca.Leaf(host); err == nil {
			t.Errorf("主机名 %q 应被拒绝", host)
		}
	}
}

func TestLeafConcurrentReturnsSameCertificate(t *testing.T) {
	ca, err := LoadOrCreate(t.TempDir())
	must(t, err)
	first, err := ca.Leaf("concurrent.example")
	must(t, err)
	const n = 32
	out := make([]*tls.Certificate, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			out[i], errs[i] = ca.Leaf("Concurrent.Example.")
		}(i)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("并发签发失败（%d）: %v", i, errs[i])
		}
		if out[i] != first {
			t.Fatalf("并发签发应命中同一缓存（%d）", i)
		}
	}
}

func TestLoadOrCreateRegeneratesIncompletePair(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remove string
	}{
		{"缺少私钥", caKeyFile},
		{"缺少证书", caCertFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			first, err := LoadOrCreate(dir)
			must(t, err)
			must(t, os.Remove(filepath.Join(dir, tc.remove)))
			second, err := LoadOrCreate(dir)
			must(t, err)
			check(t, !(bytes.Equal(first.PEM(), second.PEM())), "证书/私钥不成对时应重新生成")
			for _, name := range []string{caCertFile, caKeyFile} {
				if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
					t.Fatalf("重新生成后 %s 应存在: %v", name, err)
				}
			}
		})
	}
}

func TestLoadOrCreateRejectsCorruptFiles(t *testing.T) {
	validDir := t.TempDir()
	ca, err := LoadOrCreate(validDir)
	must(t, err)
	certPEM := ca.PEM()
	keyPEM, err := os.ReadFile(filepath.Join(validDir, caKeyFile))
	must(t, err)
	for _, tc := range []struct {
		name string
		cert []byte
		key  []byte
		want string
	}{
		{"证书不是 PEM", []byte("garbage"), keyPEM, "证书 PEM 无效"},
		{"私钥不是 PEM", certPEM, []byte("garbage"), "私钥 PEM 无效"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			must(t, os.WriteFile(filepath.Join(dir, caCertFile), tc.cert, 0o644))
			must(t, os.WriteFile(filepath.Join(dir, caKeyFile), tc.key, 0o600))
			_, err := LoadOrCreate(dir)
			check(t, err != nil, "损坏的 CA 文件应返回错误")
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误信息应包含 %q，实际为 %v", tc.want, err)
			}
		})
	}
}

func TestLoadOrCreateFailsWhenDirIsFile(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "ca-dir")
	must(t, os.WriteFile(dir, []byte("not a directory"), 0o644))
	if _, err := LoadOrCreate(dir); err == nil {
		t.Fatal("CA 目录位置被文件占用时应返回错误")
	}
}

func TestCertPaths(t *testing.T) {
	dir := filepath.Join("some", "ca", "dir")
	certPath, keyPath := CertPaths(dir)
	if certPath != filepath.Join(dir, "ca.crt") {
		t.Fatalf("证书路径错误: %q", certPath)
	}
	if keyPath != filepath.Join(dir, "ca.key") {
		t.Fatalf("私钥路径错误: %q", keyPath)
	}
}

func TestInstallPromptMentionsSafetyAndPath(t *testing.T) {
	certPath := filepath.Join("C:", "Users", "me", "AppData", "Roaming", "tongtu", "ca.crt")
	got := InstallPrompt(certPath)
	for _, want := range []string{certPath, "当前用户", "ca.crt", "tongtu cert uninstall"} {
		if !strings.Contains(got, want) {
			t.Errorf("安装说明应包含 %q，实际为:\n%s", want, got)
		}
	}
}

func TestEnsureInstalledDoesNotInstallWithoutConsent(t *testing.T) {
	dir := t.TempDir()
	var prompt string
	installed, err := EnsureInstalled(dir, func(p string) bool {
		prompt = p
		return false
	})
	must(t, err)
	check(t, !(installed), "用户拒绝后不应报告已安装")
	certPath, _ := CertPaths(dir)
	if !strings.Contains(prompt, certPath) {
		t.Fatalf("询问文字应包含证书路径 %q，实际:\n%s", certPath, prompt)
	}
	if !strings.Contains(prompt, "当前用户") {
		t.Fatalf("询问文字应说明安装范围，实际:\n%s", prompt)
	}
}

func TestEnsureInstalledCheckOnly(t *testing.T) {
	installed, err := EnsureInstalled(t.TempDir(), nil)
	must(t, err)
	check(t, !(installed), "新生成的 CA 不应已安装")
}

func TestCertStoreUnsupportedOnNonWindows(t *testing.T) {
	switch runtime.GOOS {
	case "windows", "darwin", "linux":
		t.Skipf("%s 已支持证书存储管理", runtime.GOOS)
	}
	ca, err := LoadOrCreate(t.TempDir())
	must(t, err)
	if _, err := Installed(ca); err == nil {
		t.Error("Installed 在非 Windows 平台应返回错误")
	}
	if err := Install(ca); err == nil {
		t.Error("Install 在非 Windows 平台应返回错误")
	}
	if err := Uninstall(ca); err == nil {
		t.Error("Uninstall 在非 Windows 平台应返回错误")
	}
}

func TestLeafCacheBounded(t *testing.T) {
	ca, err := LoadOrCreate(t.TempDir())
	must(t, err)
	total := maxLeafCache + 16
	for i := 0; i < total; i++ {
		host := fmt.Sprintf("leaf-%d.example.com", i)
		if _, err := ca.Leaf(host); err != nil {
			t.Fatalf("签发 %s 失败: %v", host, err)
		}
	}
	if len(ca.leafs) != maxLeafCache {
		t.Fatalf("叶证书缓存 %d 条，期望上限 %d", len(ca.leafs), maxLeafCache)
	}
	if len(ca.leafOrder) != maxLeafCache {
		t.Fatalf("淘汰队列 %d 条，期望与缓存一致（%d）", len(ca.leafOrder), maxLeafCache)
	}
	if _, ok := ca.leafs["leaf-0.example.com"]; ok {
		t.Error("最旧的叶证书应被淘汰")
	}
	latest := fmt.Sprintf("leaf-%d.example.com", total-1)
	if _, ok := ca.leafs[latest]; !ok {
		t.Errorf("最新签发的 %s 不应被淘汰", latest)
	}
	if _, err := ca.Leaf("leaf-0.example.com"); err != nil { // 重新签发一次，确认不会重复入队
		t.Fatalf("重新签发失败: %v", err)
	}
	if len(ca.leafs) != maxLeafCache || len(ca.leafOrder) != maxLeafCache {
		t.Fatalf("重新签发后缓存 %d 条 / 队列 %d 条，期望都保持 %d",
			len(ca.leafs), len(ca.leafOrder), maxLeafCache)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, ok bool, msg ...any) {
	t.Helper()
	if !ok {
		t.Fatal(msg...)
	}
}
