package grpcclient

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strings"

	"gophkeeper/internal/client/keeper"
)

// fingerprint возвращает отпечаток сертификата вида "AB:CD:...".
func fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return formatFingerprint(sum[:])
}

func formatFingerprint(sum []byte) string {
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":")
}

// ParseFingerprint приводит отпечаток к виду "AB:CD:...". Регистр, пробелы и
// двоеточия не важны. Пустая строка остается пустой.
func ParseFingerprint(value string) (string, error) {
	value = strings.NewReplacer(":", "", " ", "").Replace(strings.TrimSpace(value))
	if value == "" {
		return "", nil
	}
	sum, err := hex.DecodeString(value)
	if err != nil || len(sum) != sha256.Size {
		return "", errors.New("неверный формат отпечатка сертификата: нужен SHA-256")
	}
	return formatFingerprint(sum), nil
}

// CheckCA проверяет, что данные содержат хотя бы один сертификат PEM.
func CheckCA(data []byte) error {
	if !x509.NewCertPool().AppendCertsFromPEM(data) {
		return errors.New("в файле CA нет сертификатов в формате PEM")
	}
	return nil
}

// tlsConfig проверяет сертификат сам: стандартная проверка не умеет отпечатки.
// Проверка выполняется при рукопожатии, то есть до отправки любых данных.
// Функция report получает результат: gRPC сохраняет от ошибки только текст.
func tlsConfig(cfg Config, report func(*keeper.UntrustedCertError)) (*tls.Config, error) {
	host, _, err := net.SplitHostPort(cfg.Address)
	if err != nil || host == "" {
		return nil, fmt.Errorf("неверный адрес сервера %q: нужен host:port", cfg.Address)
	}
	pinned, err := ParseFingerprint(cfg.Fingerprint)
	if err != nil {
		return nil, err
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		roots = x509.NewCertPool()
	}
	if len(cfg.CA) > 0 {
		if err := CheckCA(cfg.CA); err != nil {
			return nil, err
		}
		roots.AppendCertsFromPEM(cfg.CA)
	}

	verify := func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return errors.New("сервер не прислал сертификат")
		}
		leaf := state.PeerCertificates[0]
		actual := fingerprint(leaf)
		if pinned != "" && pinned == actual {
			report(nil)
			return nil
		}
		// Если отпечаток сохранен, другой сертификат не принимается, даже
		// подписанный известным центром сертификации.
		if pinned == "" {
			intermediates := x509.NewCertPool()
			for _, cert := range state.PeerCertificates[1:] {
				intermediates.AddCert(cert)
			}
			_, err := leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: roots, Intermediates: intermediates})
			if err == nil {
				report(nil)
				return nil
			}
		}
		untrusted := &keeper.UntrustedCertError{
			Fingerprint: actual,
			Previous:    pinned,
			Subject:     leaf.Subject.String(),
			NotAfter:    leaf.NotAfter,
		}
		report(untrusted)
		return untrusted
	}
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		ServerName:         host,
		InsecureSkipVerify: true, //nolint:gosec // сертификат проверяет VerifyConnection
		VerifyConnection:   verify,
	}, nil
}
