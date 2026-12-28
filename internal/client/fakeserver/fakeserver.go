// Package fakeserver содержит сервер в памяти для тестов клиента. Он ведет себя
// так, как описано в protobuf/keeper.proto, и умеет имитировать сбои.
package fakeserver

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"gophkeeper/pkg/proto"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	googleproto "google.golang.org/protobuf/proto"
)

// CertOptions параметры тестового сертификата.
type CertOptions struct {
	Host    string // имя или IP, по умолчанию 127.0.0.1
	Expired bool
	CA      *Cert // издатель, nil - самоподписанный
	IsCA    bool
}

// Cert сертификат с ключом.
type Cert struct {
	TLS  tls.Certificate
	Leaf *x509.Certificate
	PEM  []byte
}

// NewCert создает сертификат.
func NewCert(t testing.TB, opts CertOptions) *Cert {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "gophkeeper test"},
		NotBefore:             time.Now().Add(-2 * time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  opts.IsCA,
	}
	if opts.IsCA {
		template.KeyUsage |= x509.KeyUsageCertSign
	}
	if opts.Expired {
		template.NotAfter = time.Now().Add(-time.Hour)
	}
	if opts.Host == "" {
		opts.Host = "127.0.0.1"
	}
	if ip := net.ParseIP(opts.Host); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{opts.Host}
	}
	parent, signer := template, any(key)
	if opts.CA != nil {
		parent, signer = opts.CA.Leaf, opts.CA.TLS.PrivateKey
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &Cert{
		TLS:  tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf},
		Leaf: leaf,
		PEM:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
	}
}

// Record запись на сервере.
type Record struct {
	Data        *proto.FieldKeep
	Version     int64
	File        []byte
	FileVersion int64
}

type user struct {
	password string
	key      []byte
	records  map[string]*Record
	deleted  map[string]bool
}

func (u *user) clone() *user {
	res := &user{password: u.password, key: u.key, records: map[string]*Record{}, deleted: maps.Clone(u.deleted)}
	for id, rec := range u.records {
		copied := *rec
		res.records[id] = &copied
	}
	return res
}

// Server сервер в памяти.
type Server struct {
	proto.UnimplementedGophKeeperServer

	Address string

	mu      sync.Mutex
	grpc    *grpc.Server
	users   map[string]*user
	tokens  map[string]string
	calls   map[string]int
	before  func(method string) error
	after   func(method string) error
	maxFile int
	closed  bool // регистрация закрыта
}

// Start запускает сервер на свободном порту.
func Start(t testing.TB, cert *Cert) *Server {
	t.Helper()
	s := &Server{users: map[string]*user{}, tokens: map[string]string{}, calls: map[string]int{}}
	s.listen(t, "127.0.0.1:0", cert)
	t.Cleanup(s.Stop)
	return s
}

func (s *Server) listen(t testing.TB, address string, cert *Cert) {
	t.Helper()
	listener, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(
		grpc.Creds(credentials.NewServerTLSFromCert(&cert.TLS)),
		grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			method := info.FullMethod[len("/gophkeeper.GophKeeper/"):]
			if err := s.hook(method, true); err != nil {
				return nil, err
			}
			resp, err := handler(ctx, req)
			if err != nil {
				return nil, err
			}
			return resp, s.hook(method, false)
		}),
		grpc.StreamInterceptor(func(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			method := info.FullMethod[len("/gophkeeper.GophKeeper/"):]
			if err := s.hook(method, true); err != nil {
				return err
			}
			if err := handler(srv, stream); err != nil {
				return err
			}
			return s.hook(method, false)
		}),
	)
	proto.RegisterGophKeeperServer(server, s)
	s.mu.Lock()
	s.Address, s.grpc = listener.Addr().String(), server
	s.mu.Unlock()
	go func() { _ = server.Serve(listener) }()
}

// Stop останавливает сервер, данные остаются.
func (s *Server) Stop() {
	s.mu.Lock()
	server := s.grpc
	s.mu.Unlock()
	server.Stop()
}

// Restart запускает остановленный сервер на прежнем адресе.
func (s *Server) Restart(t testing.TB, cert *Cert) {
	t.Helper()
	s.listen(t, s.Address, cert)
}

func (s *Server) hook(method string, before bool) error {
	s.mu.Lock()
	fn := s.after
	if before {
		s.calls[method]++
		fn = s.before
	}
	s.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(method)
}

// Before задает функцию, которая вызывается до обработки запроса.
func (s *Server) Before(fn func(method string) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before = fn
}

// After задает функцию, которая вызывается после выполнения запроса. Ее ошибка
// заменяет ответ, то есть имитирует его потерю.
func (s *Server) After(fn func(method string) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.after = fn
}

// Calls возвращает число вызовов метода.
func (s *Server) Calls(method string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[method]
}

// SetMaxFile ограничивает размер файла, 0 - без ограничения.
func (s *Server) SetMaxFile(size int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.maxFile = size
}

// CloseRegistration запрещает регистрацию.
func (s *Server) CloseRegistration() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
}

// ExpireTokens делает все токены недействительными.
func (s *Server) ExpireTokens() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.tokens)
}

// AddUser создает пользователя без ключа данных.
func (s *Server) AddUser(login string, password string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[login] = &user{password: password, records: map[string]*Record{}, deleted: map[string]bool{}}
}

// Key возвращает зашифрованный ключ пользователя.
func (s *Server) Key(login string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.users[login].key
}

// SetUserKey подменяет зашифрованный ключ пользователя.
func (s *Server) SetUserKey(login string, key []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[login].key = key
}

// Records дает доступ к записям пользователя.
func (s *Server) Records(login string, fn func(records map[string]*Record)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s.users[login].records)
}

// Snapshot запоминает данные сервера. Возвращенная функция возвращает их, как
// при восстановлении из резервной копии, и сбрасывает токены.
func (s *Server) Snapshot() (restore func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	copyUsers := func(src map[string]*user) map[string]*user {
		res := map[string]*user{}
		for login, u := range src {
			res[login] = u.clone()
		}
		return res
	}
	saved := copyUsers(s.users)
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.users = copyUsers(saved)
		clear(s.tokens)
	}
}

var (
	errAuth     = status.Error(codes.Unauthenticated, "unauthenticated")
	errVersion  = status.Error(codes.Aborted, "version mismatch")
	errNotFound = status.Error(codes.NotFound, "not found")
)

func (s *Server) token(login string) string {
	token := fmt.Sprintf("token-%d", time.Now().UnixNano())
	s.tokens[token] = login
	return token
}

// auth вызывается с захваченным mu.
func (s *Server) auth(ctx context.Context) (*user, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	values := md.Get("Authorization")
	if len(values) == 0 {
		return nil, errAuth
	}
	u, ok := s.users[s.tokens[values[0]]]
	if !ok {
		return nil, errAuth
	}
	return u, nil
}

func (s *Server) Register(_ context.Context, in *proto.RegisterRequest) (*proto.RegisterResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, status.Error(codes.PermissionDenied, "registration closed")
	}
	if _, ok := s.users[in.GetLogin()]; ok {
		return nil, status.Error(codes.AlreadyExists, "user exists")
	}
	s.users[in.GetLogin()] = &user{password: in.GetPassword(), key: in.GetWrappedKey(), records: map[string]*Record{}, deleted: map[string]bool{}}
	return &proto.RegisterResponse{Token: s.token(in.GetLogin())}, nil
}

func (s *Server) Login(_ context.Context, in *proto.LoginRequest) (*proto.LoginResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[in.GetLogin()]
	if !ok || u.password != in.GetPassword() {
		return nil, errAuth
	}
	return &proto.LoginResponse{Token: s.token(in.GetLogin()), WrappedKey: u.key}, nil
}

func (s *Server) SetKey(ctx context.Context, in *proto.SetKeyRequest) (*proto.SetKeyResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.auth(ctx)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(u.key, in.GetOldWrappedKey()) {
		return nil, errVersion
	}
	u.key = in.GetWrappedKey()
	return &proto.SetKeyResponse{}, nil
}

func (s *Server) AddField(ctx context.Context, in *proto.AddFieldKeepRequest) (*proto.AddFieldKeepResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.auth(ctx)
	if err != nil {
		return nil, err
	}
	for _, other := range s.users {
		if _, ok := other.records[in.GetUuid()]; ok || other.deleted[in.GetUuid()] {
			return nil, status.Error(codes.AlreadyExists, "record exists")
		}
	}
	u.records[in.GetUuid()] = &Record{Data: in.GetData(), Version: 1}
	return &proto.AddFieldKeepResponse{Uuid: in.GetUuid(), Version: 1}, nil
}

func (s *Server) EditField(ctx context.Context, in *proto.EditFieldKeepRequest) (*proto.EditFieldKeepResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.auth(ctx)
	if err != nil {
		return nil, err
	}
	rec, ok := u.records[in.GetUuid()]
	if !ok {
		return nil, errNotFound
	}
	if in.GetBaseVersion() != 0 && in.GetBaseVersion() != rec.Version {
		return nil, errVersion
	}
	rec.Data = in.GetData()
	rec.Version++
	if rec.Data.GetFileName() == "" {
		rec.File, rec.FileVersion = nil, 0
	}
	return &proto.EditFieldKeepResponse{Version: rec.Version}, nil
}

func (s *Server) DelField(ctx context.Context, in *proto.DeleteFieldKeepRequest) (*proto.DeleteFieldKeepResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.auth(ctx)
	if err != nil {
		return nil, err
	}
	rec, ok := u.records[in.GetUuid()]
	if !ok {
		return nil, errNotFound
	}
	if in.GetBaseVersion() != 0 && in.GetBaseVersion() != rec.Version {
		return nil, errVersion
	}
	delete(u.records, in.GetUuid())
	u.deleted[in.GetUuid()] = true
	return &proto.DeleteFieldKeepResponse{Uuid: in.GetUuid()}, nil
}

func (s *Server) ListFields(ctx context.Context, _ *proto.ListFieldsKeepRequest) (*proto.ListFieldsKeepResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.auth(ctx)
	if err != nil {
		return nil, err
	}
	resp := &proto.ListFieldsKeepResponse{
		Data: map[string]*proto.FieldKeep{}, Versions: map[string]int64{}, FileVersions: map[string]int64{},
	}
	for id, rec := range u.records {
		resp.Data[id] = googleproto.Clone(rec.Data).(*proto.FieldKeep)
		resp.Versions[id], resp.FileVersions[id] = rec.Version, rec.FileVersion
	}
	resp.Deleted = slices.Sorted(maps.Keys(u.deleted))
	return resp, nil
}

func (s *Server) Upload(stream proto.GophKeeper_UploadServer) error {
	var id string
	var data []byte
	s.mu.Lock()
	limit := s.maxFile
	_, err := s.auth(stream.Context())
	s.mu.Unlock()
	if err != nil {
		return err
	}
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if id == "" {
			id = req.GetUuid()
		}
		data = append(data, req.GetChunk()...)
		if limit > 0 && len(data) > limit {
			return status.Error(codes.ResourceExhausted, "file too large")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.auth(stream.Context())
	if err != nil {
		return err
	}
	rec, ok := u.records[id]
	if !ok {
		return errNotFound
	}
	rec.File = data
	rec.FileVersion++
	return stream.SendAndClose(&proto.FileUploadResponse{FileVersion: rec.FileVersion})
}

func (s *Server) Download(req *proto.FileDownRequest, stream proto.GophKeeper_DownloadServer) error {
	s.mu.Lock()
	u, err := s.auth(stream.Context())
	var data []byte
	if err == nil {
		rec, ok := u.records[req.GetUuid()]
		if !ok || rec.FileVersion == 0 {
			err = errNotFound
		} else {
			data = rec.File
		}
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	for chunk := range slices.Chunk(data, 32*1024) {
		if err := stream.Send(&proto.FileDownResponse{Chunk: chunk}); err != nil {
			return err
		}
	}
	return nil
}
