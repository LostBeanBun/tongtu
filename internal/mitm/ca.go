// Package mitm 管理「无 SNI 反代」所需的本地根证书（CA）及其安装状态。
package mitm

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	caCertFile = "ca.crt"
	caKeyFile  = "ca.key"

	// maxLeafCache 限制按 SNI 缓存的叶证书数量。每个叶证书都带一把独立私钥，
	// 不设上限时，通配反代域名下的海量子域会让内存随访问量一直增长。
	maxLeafCache = 256
)

// CA 是本地根证书及其签发能力。
type CA struct {
	dir       string
	cert      *x509.Certificate
	key       *ecdsa.PrivateKey
	pem       []byte
	mu        sync.RWMutex
	leafs     map[string]*tls.Certificate
	leafOrder []string // 叶证书的签发顺序，缓存满时淘汰最旧的一条
}

// CertPaths 返回 CA 证书/私钥文件路径。
func CertPaths(dir string) (certPath, keyPath string) {
	return filepath.Join(dir, caCertFile), filepath.Join(dir, caKeyFile)
}

// LoadOrCreate 加载本地 CA；不存在时自动生成 ECDSA P-256 根证书。
func LoadOrCreate(dir string) (*CA, error) {
	certPath, keyPath := CertPaths(dir)
	certPEM, cErr := os.ReadFile(certPath)
	keyPEM, kErr := os.ReadFile(keyPath)
	if cErr == nil && kErr == nil {
		ca, err := fromPEM(certPEM, keyPEM)
		if err != nil {
			return nil, err
		}
		ca.dir = dir
		return ca, nil
	}
	if !os.IsNotExist(cErr) && !os.IsNotExist(kErr) {
		return nil, fmt.Errorf("读取本地 CA 失败: %w", errorsFirst(cErr, kErr))
	}
	ca, certOut, keyOut, err := generate()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(certPath, certOut, 0o644); err != nil {
		return nil, fmt.Errorf("写入 CA 证书失败: %w", err)
	}
	if err := os.WriteFile(keyPath, keyOut, 0o600); err != nil {
		return nil, fmt.Errorf("写入 CA 私钥失败: %w", err)
	}
	ca.dir = dir
	return ca, nil
}

func generate() (*CA, []byte, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("生成 CA 密钥失败: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "Tongtu Local Root CA", Organization: []string{"Tongtu"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLen:            0,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("签发 CA 证书失败: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, nil, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return &CA{cert: cert, key: key, pem: certPEM, leafs: map[string]*tls.Certificate{}}, certPEM, keyPEM, nil
}

func fromPEM(certPEM, keyPEM []byte) (*CA, error) {
	cb, _ := pem.Decode(certPEM)
	if cb == nil {
		return nil, fmt.Errorf("CA 证书 PEM 无效")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, fmt.Errorf("解析 CA 证书失败: %w", err)
	}
	kb, _ := pem.Decode(keyPEM)
	if kb == nil {
		return nil, fmt.Errorf("CA 私钥 PEM 无效")
	}
	key, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return nil, fmt.Errorf("解析 CA 私钥失败: %w", err)
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || !pub.Equal(&key.PublicKey) {
		return nil, fmt.Errorf("CA 证书与私钥不匹配")
	}
	return &CA{cert: cert, key: key, pem: certPEM, leafs: map[string]*tls.Certificate{}}, nil
}

// Leaf 返回（并缓存）为 host 签发的服务器证书。
func (ca *CA) Leaf(host string) (*tls.Certificate, error) {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" {
		return nil, fmt.Errorf("空主机名")
	}
	now := time.Now()
	ca.mu.RLock()
	if c, ok := ca.leafs[host]; ok && leafValidAt(c, now) {
		ca.mu.RUnlock()
		return c, nil
	}
	ca.mu.RUnlock()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: host},
		NotBefore:             now.Add(-24 * time.Hour),
		NotAfter:              now.Add(397 * 24 * time.Hour),
		DNSNames:              []string{host},
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return nil, fmt.Errorf("为 %s 签发证书失败: %w", host, err)
	}
	parsed, _ := x509.ParseCertificate(der)
	leaf := &tls.Certificate{
		Certificate: [][]byte{der, ca.cert.Raw},
		PrivateKey:  key,
		Leaf:        parsed,
	}
	ca.mu.Lock()
	defer ca.mu.Unlock()
	if c, ok := ca.leafs[host]; ok && leafValidAt(c, time.Now()) {
		return c, nil
	}
	ca.rememberLeafLocked(host, leaf)
	return leaf, nil
}

func leafValidAt(c *tls.Certificate, now time.Time) bool {
	if c == nil {
		return false
	}
	if c.Leaf == nil {
		return true
	}
	return c.Leaf.NotAfter.After(now.Add(24 * time.Hour))
}

// rememberLeafLocked 写入叶证书缓存；满时按签发顺序淘汰最旧的一条（调用方需持有 ca.mu）。
func (ca *CA) rememberLeafLocked(host string, leaf *tls.Certificate) {
	if len(ca.leafs) >= maxLeafCache {
		for len(ca.leafOrder) > 0 {
			old := ca.leafOrder[0]
			ca.leafOrder = ca.leafOrder[1:]
			if _, ok := ca.leafs[old]; ok {
				delete(ca.leafs, old)
				break
			}
		}
		if len(ca.leafs) >= maxLeafCache {
			for h := range ca.leafs { // 兜底：正常路径不会走到这里
				delete(ca.leafs, h)
				break
			}
		}
	}
	ca.leafs[host] = leaf
	ca.leafOrder = append(ca.leafOrder, host)
}

// PEM 返回 CA 证书 PEM 内容。
func (ca *CA) PEM() []byte { return ca.pem }

// CommonName 返回 CA 证书的 CommonName（用于系统钥匙串查询）。
func (ca *CA) CommonName() string {
	if ca != nil && ca.cert != nil && ca.cert.Subject.CommonName != "" {
		return ca.cert.Subject.CommonName
	}
	return "Tongtu Local Root CA"
}

// Thumbprint 返回 CA 证书的 SHA1 指纹（大写十六进制，certutil 查询用）。
func (ca *CA) Thumbprint() string {
	sum := sha1.Sum(ca.cert.Raw)
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

// Installed 检查 CA 是否已装入当前系统的受信任根证书存储。
func Installed(ca *CA) (bool, error) {
	return installedPlatform(ca)
}

// Install 将 CA 装入受信任根证书存储。
func Install(ca *CA) error {
	certPath, _ := CertPaths(ca.dir)
	if _, err := os.Stat(certPath); err != nil {
		tmp, terr := os.CreateTemp("", "tongtu-ca-*.crt")
		if terr != nil {
			return terr
		}
		certPath = tmp.Name()
		defer os.Remove(certPath)
		if _, werr := tmp.Write(ca.PEM()); werr != nil {
			tmp.Close()
			return werr
		}
		tmp.Close()
	}
	return installPlatform(ca, certPath)
}

// Uninstall 将 CA 从受信任根证书存储移除（幂等）。
func Uninstall(ca *CA) error {
	return uninstallPlatform(ca)
}

// InstallPrompt 返回安装根证书的说明文字（GUI 弹框与终端提示共用同一份说法）。
func InstallPrompt(certPath string) string {
	storeDesc := "仅安装到【当前用户】存储（无需管理员），私钥留在本机"
	switch runtime.GOOS {
	case "darwin":
		storeDesc = "安装到【当前用户登录钥匙串】（系统会弹出密码或触控 ID 确认），私钥留在本机"
	case "linux":
		storeDesc = "安装到系统信任库（供当前用户及系统应用信任，可能需要系统授权弹窗 / sudo），并尝试同步到 Chrome/NSS 证书库"
	}
	return "首次启用「无 SNI 反代」需要安装本地根证书：\n\n" +
		"  · " + storeDesc + "\n" +
		"  · 仅对配置列出的域名解密（默认 steamcommunity / raw.githubusercontent），其余流量端到端隧道不解密\n" +
		"  · Firefox 使用自带证书库，需手动导入 ca.crt；卸载：tongtu cert uninstall\n\n" +
		fmt.Sprintf("证书文件：%s", certPath)
}

// EnsureInstalled 确保根证书已安装到当前用户存储。
func EnsureInstalled(dir string, ask func(prompt string) bool) (installed bool, err error) {
	ca, err := LoadOrCreate(dir)
	if err != nil {
		return false, err
	}
	if ok, _ := Installed(ca); ok {
		return true, nil
	}
	if ask == nil {
		return false, nil
	}
	certPath, _ := CertPaths(dir)
	if !ask(InstallPrompt(certPath)) {
		return false, nil
	}
	if err := Install(ca); err != nil {
		return false, err
	}
	return true, nil
}

func errorsFirst(a, b error) error {
	if a != nil {
		return a
	}
	return b
}
