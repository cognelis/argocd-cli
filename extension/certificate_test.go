package commands

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	certapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/certificate"
	appv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/grpc-ecosystem/grpc-gateway/runtime"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/crypto/ssh"
	"google.golang.org/grpc"
)

type productCerts struct {
	certapi.UnimplementedCertificateServiceServer
	t                *testing.T
	created, deleted atomic.Int32
}

func productRegisterCerts(t *testing.T, rpc *grpc.Server, gateway *runtime.ServeMux) *productCerts {
	s := &productCerts{t: t}
	certapi.RegisterCertificateServiceServer(rpc, s)
	require.NoError(t, certapi.RegisterCertificateServiceHandlerServer(t.Context(), gateway, s))
	return s
}
func (s *productCerts) ListCertificates(_ context.Context, q *certapi.RepositoryCertificateQuery) (*appv1.RepositoryCertificateList, error) {
	require.Equal(s.t, "ssh", q.CertType)
	require.Equal(s.t, "*.invalid", q.HostNamePattern)
	return &appv1.RepositoryCertificateList{Items: []appv1.RepositoryCertificate{{ServerName: "two.invalid", CertType: "ssh", CertSubType: "ssh-ed25519"}, {ServerName: "one.invalid", CertType: "ssh", CertSubType: "ssh-ed25519"}}}, nil
}
func (s *productCerts) DeleteCertificate(_ context.Context, q *certapi.RepositoryCertificateQuery) (*appv1.RepositoryCertificateList, error) {
	require.Equal(s.t, "ssh-ed25519", q.CertSubType)
	require.Equal(s.t, "one.invalid", q.HostNamePattern)
	s.deleted.Add(1)
	return &appv1.RepositoryCertificateList{Items: []appv1.RepositoryCertificate{{ServerName: "one.invalid", CertType: "ssh", CertSubType: "ssh-ed25519"}}}, nil
}
func (s *productCerts) CreateCertificate(_ context.Context, q *certapi.RepositoryCertificateCreateRequest) (*appv1.RepositoryCertificateList, error) {
	require.True(s.t, q.Upsert)
	require.NotEmpty(s.t, q.Certificates.Items)
	items := q.Certificates.Items
	if items[0].CertType == "ssh" {
		require.Len(s.t, items, 2)
		require.Equal(s.t, "ssh-ed25519", items[0].CertSubType)
		require.Equal(s.t, "two.invalid", items[1].ServerName)
		_, _, _, _, err := ssh.ParseAuthorizedKey(append([]byte("ssh-ed25519 "), items[1].CertData...))
		require.NoError(s.t, err)
	} else {
		require.Len(s.t, items, 1)
		block, rest := pem.Decode(items[0].CertData)
		require.NotNil(s.t, block)
		require.Empty(s.t, bytes.TrimSpace(rest))
	}
	s.created.Add(1)
	return q.Certificates, nil
}
func productTestCerts(t *testing.T, check, fail func(...string) string, ca []byte) {
	t.Helper()
	dir := t.TempDir()
	tlsFile, hosts := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "known_hosts")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca})
	require.NoError(t, os.WriteFile(tlsFile, bytes.Repeat(cert, 2), 0600))
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	key, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)
	line := append([]byte("one.invalid,two.invalid "), ssh.MarshalAuthorizedKey(key)...)
	require.NoError(t, os.WriteFile(hosts, line, 0600))
	table := check("cert", "list", "--cert-type", "ssh", "--hostname-pattern", "*.invalid")
	require.True(t, strings.Index(table, "one.invalid") < strings.Index(table, "two.invalid"))
	require.Contains(t, check("cert", "add-ssh", "--batch", "--from", hosts, "--upsert"), "2 SSH")
	require.Contains(t, check("cert", "add-tls", "repo.invalid", "--from", tlsFile, "--upsert"), "1 unique")
	require.Contains(t, check("cert", "rm", "one.invalid", "--cert-type", "ssh", "--cert-sub-type", "ssh-ed25519"), "Removed cert")
	require.Contains(t, fail("cert", "rm", "*"), "wildcard")
	require.Contains(t, fail("cert", "add-ssh", "--from", hosts), "--batch")
	secret := rand.Text()
	hash := check("account", "bcrypt", "--password", secret)
	require.NoError(t, bcrypt.CompareHashAndPassword([]byte(hash), []byte(secret)))
}
