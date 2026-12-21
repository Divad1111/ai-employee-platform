package grpcclient_test

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	grpcclient "github.com/ai-employee-platform/workstation/internal/controlplane/grpc"
	"github.com/ai-employee-platform/workstation/internal/identity"
)

func TestDialRejectsIncompleteIdentity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := grpcclient.Dial(ctx, "127.0.0.1:1", &identity.Bundle{})
	if err == nil {
		t.Fatal("身份不完整应失败")
	}
}

func TestDialVerifiesEndpointSAN(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "192.0.2.1"} {
		t.Run(ip, func(t *testing.T) {
			b, key, err := identity.Generate()
			if err != nil {
				t.Fatal(err)
			}
			// 同一受信任证书和旧版允许的 CN，仅改变 IP SAN。
			tmpl := &x509.Certificate{
				SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "control-plane"},
				NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
				IPAddresses: []net.IP{net.ParseIP(ip)},
			}
			der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
			if err != nil {
				t.Fatal(err)
			}
			b.CertPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
			b.CAPEM = b.CertPEM
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
				MinVersion:   tls.VersionTLS13,
				Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
			})))
			defer srv.Stop()
			go srv.Serve(listener)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			client, err := grpcclient.Dial(ctx, listener.Addr().String(), b)
			if client != nil {
				defer client.Close()
			}
			if ip == "127.0.0.1" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "x509:") {
				t.Fatalf("SAN 不匹配应触发证书校验错误，实际 %v", err)
			}
		})
	}
}
