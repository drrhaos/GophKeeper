// Package keyfile создает и читает сертификат и ключ подписи токенов сервера.
package keyfile

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gophkeeper/internal/logger"
	"gophkeeper/internal/server/configure"

	"go.uber.org/zap"
)

const (
	certYears    = 10
	minSecretLen = 32
)

// pairTimeout сколько ждать, пока другой процесс запишет вторую половину пары.
var pairTimeout = 2 * time.Second

// Fingerprint возвращает SHA-256 сертификата в формате openssl x509 -fingerprint.
func Fingerprint(cert tls.Certificate) string {
	sum := sha256.Sum256(cert.Certificate[0])
	return strings.ReplaceAll(fmt.Sprintf("% X", sum[:]), " ", ":")
}

// Certificate читает сертификат из CERT_FILE и KEY_FILE. Если они не заданы, читает
// пару из рабочей директории, а при первом запуске создает ее.
func Certificate(cfg configure.Config) (tls.Certificate, error) {
	certFile, keyFile := cfg.CertFile, cfg.KeyFile
	if certFile == "" && keyFile == "" {
		certFile, keyFile = cfg.DefaultCertPaths()
		if err := ensurePair(certFile, keyFile, cfg.TLSHosts); err != nil {
			return tls.Certificate{}, fmt.Errorf("сертификат: %w", err)
		}
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("сертификат: %w", err)
	}

	now := time.Now()
	if now.After(cert.Leaf.NotAfter) || now.Before(cert.Leaf.NotBefore) {
		logger.Log.Warn("Срок действия сертификата не включает текущую дату",
			zap.Time("с", cert.Leaf.NotBefore), zap.Time("до", cert.Leaf.NotAfter))
	}
	for _, host := range splitHosts(cfg.TLSHosts) {
		if err := cert.Leaf.VerifyHostname(host); err != nil {
			logger.Log.Warn("Сертификат не включает имя из TLS_HOSTS, для нового сертификата удалите старый вместе с ключом",
				zap.String("имя", host), zap.String("файл", certFile))
		}
	}
	return cert, nil
}

func splitHosts(hosts string) (list []string) {
	for _, host := range strings.Split(hosts, ",") {
		if host = strings.TrimSpace(host); host != "" {
			list = append(list, host)
		}
	}
	return list
}

func exists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// ensurePair создает пару, если нет обоих файлов. Существующие файлы не меняются.
func ensurePair(certFile string, keyFile string, hosts string) error {
	deadline := time.Now().Add(pairTimeout)
	for {
		hasCert, errCert := exists(certFile)
		hasKey, errKey := exists(keyFile)
		if err := errors.Join(errCert, errKey); err != nil {
			return err
		}
		switch {
		case hasCert && hasKey:
			return nil
		case !hasCert && !hasKey:
			// Если ключ успел создать другой процесс, ждем его сертификат.
			err := createPair(certFile, keyFile, hosts)
			if err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
		case time.Now().After(deadline):
			present, missing := certFile, keyFile
			if hasKey {
				present, missing = keyFile, certFile
			}
			return fmt.Errorf("есть %s, но нет %s: восстановите его или удалите оставшийся файл, чтобы создать новую пару",
				present, missing)
		default:
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func isASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' })
}

func createPair(certFile string, keyFile string, hosts string) error {
	names := []string{"localhost", "127.0.0.1", "::1"}
	if hostname, err := os.Hostname(); err == nil && hostname != "" && isASCII(hostname) {
		names = append(names, hostname)
	}
	for _, host := range splitHosts(hosts) {
		if !isASCII(host) {
			return fmt.Errorf("имя %q в TLS_HOSTS должно быть в ASCII (punycode)", host)
		}
		names = append(names, host)
	}

	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          serial.Add(serial, big.NewInt(1)),
		Subject:               pkix.Name{CommonName: "GophKeeper"},
		NotBefore:             now.Add(-time.Hour), // часы клиента могут отставать
		NotAfter:              now.AddDate(certYears, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	seen := map[string]bool{}
	for _, name := range names {
		ip := net.ParseIP(name)
		if ip != nil {
			name = ip.String()
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		if ip != nil {
			template.IPAddresses = append(template.IPAddresses, ip)
		} else {
			template.DNSNames = append(template.DNSNames, name)
		}
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	// Ключ записывается первым: кто его создал, тот создает и сертификат.
	err = writeNew(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600)
	if err != nil {
		return err
	}
	err = writeNew(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
	if err != nil {
		return err
	}
	logger.Log.Info("Создан самоподписанный сертификат", zap.String("файл", certFile),
		zap.Strings("имена", template.DNSNames), zap.Any("адреса", template.IPAddresses))
	return nil
}

// Secret возвращает ключ подписи JWT: SECRET_KEY или созданный при первом запуске файл.
func Secret(cfg configure.Config) (string, error) {
	if cfg.SecretKey != "" {
		return cfg.SecretKey, nil
	}
	path := cfg.SecretPath()
	ok, err := exists(path)
	if err == nil && !ok {
		err = writeNew(path, []byte(rand.Text()+rand.Text()+"\n"), 0o600)
		if errors.Is(err, fs.ErrExist) {
			err = nil // файл одновременно создал другой процесс
		}
	}
	if err != nil {
		return "", fmt.Errorf("ключ подписи токенов: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("ключ подписи токенов: %w", err)
	}
	secret := strings.TrimSpace(string(data))
	if len(secret) < minSecretLen {
		return "", fmt.Errorf("ключ подписи токенов в %s короче %d символов", path, minSecretLen)
	}
	return secret, nil
}

// writeNew целиком создает файл path. Если он уже есть, возвращает fs.ErrExist.
func writeNew(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*") // права 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	// Link, в отличие от Rename, не заменяет существующий файл.
	err = os.Link(tmp.Name(), path)
	if err == nil || errors.Is(err, fs.ErrExist) {
		return err
	}
	// Не все файловые системы поддерживают жесткие ссылки.
	if ok, errStat := exists(path); errStat != nil || ok {
		return errors.Join(errStat, fs.ErrExist)
	}
	return os.Rename(tmp.Name(), path)
}
