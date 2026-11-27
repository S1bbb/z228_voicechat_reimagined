package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"
	"zalupa228local/internal/cert"
)

func TestInstallationOverSSH(t *testing.T) {
	_, hostKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	_, clientKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyBlock, err := ssh.MarshalPrivateKeyWithPassphrase(clientKey, "test", []byte("local passphrase"))
	if err != nil {
		t.Fatal(err)
	}
	assets := t.TempDir()
	const payload = "bundled Linux binary"
	if err := os.WriteFile(filepath.Join(assets, "z228-linux-arm64"), []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	tls, err := cert.LoadOrCreate(state, nil)
	if err != nil {
		t.Fatal(err)
	}
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tls.Certificate[0]})
	admin, access := strings.Repeat("ab", 24), strings.Repeat("cd", 24)
	const staging = "/tmp/z228-selfhost.QA123456"
	var authCalls, installs atomic.Int32
	server := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, _ []byte) (*ssh.Permissions, error) {
			authCalls.Add(1)
			return nil, nil
		},
		PublicKeyCallback: func(_ ssh.ConnMetadata, _ ssh.PublicKey) (*ssh.Permissions, error) {
			authCalls.Add(1)
			return nil, nil
		},
	}
	server.AddHostKey(hostSigner)
	host, port := sshFixture(t, server, func(command string, input []byte) (string, bool) {
		switch command {
		case "uname -sm; id -u":
			return "Linux aarch64\n1000\n", true
		case "mktemp -d /tmp/z228-selfhost.XXXXXXXX":
			return staging + "\n", true
		case "umask 077; cat > " + staging + "/install.sh":
			return "", bytes.Equal(input, []byte(installScript))
		case "umask 077; cat > " + staging + "/z228.service":
			return "", bytes.Equal(input, []byte(serviceUnit))
		case "umask 077; cat > " + staging + "/z228":
			return "", string(input) == payload
		case "sudo -n bash " + staging + "/install.sh " + staging,
			"sudo -S -p '' bash " + staging + "/install.sh " + staging:
			installs.Add(1)
			want := ""
			if strings.Contains(command, "sudo -S") {
				want = "local password\n"
			}
			return "SERVER_PASSWORD=" + access + "\nADMIN_PASSWORD=" + admin + "\n" + string(certificate), string(input) == want
		case "rm -rf -- " + staging:
			return "", true
		default:
			return "", false
		}
	})
	req := request{Host: host, Port: port, User: "ubuntu", Password: "local password"}
	probe, err := run(req, assets)
	if err != nil || probe.Fingerprint != ssh.FingerprintSHA256(hostSigner.PublicKey()) || authCalls.Load() != 0 {
		t.Fatalf("probe: %v, auth calls: %d", err, authCalls.Load())
	}
	req.Fingerprint = "changed host key"
	if _, err := run(req, assets); err == nil || !strings.Contains(err.Error(), "SSH-отпечаток изменился") || authCalls.Load() != 0 {
		t.Fatalf("changed host: %v, auth calls: %d", err, authCalls.Load())
	}
	req.Fingerprint = probe.Fingerprint
	for _, method := range []string{"password", "key"} {
		t.Run(method, func(t *testing.T) {
			if method == "key" {
				req.Password = ""
				req.PrivateKey = string(pem.EncodeToMemory(keyBlock))
				req.Passphrase = "local passphrase"
			}
			result, err := run(req, assets)
			if err != nil {
				t.Fatal(err)
			}
			invite, err := url.Parse(result.Invite)
			if err != nil || invite.Scheme != "z228" || invite.Port() != httpsPort || invite.Query().Get("k") != access ||
				len(invite.Query().Get("fp")) != 43 || result.AdminPassword != admin {
				t.Fatal("invalid credentials or pinned invite")
			}
		})
	}
	if got := installs.Load(); got != 2 {
		t.Fatalf("install commands: %d", got)
	}
}

func sshFixture(t *testing.T, config *ssh.ServerConfig, exec func(string, []byte) (string, bool)) (string, uint16) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			tcp, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer tcp.Close()
				_, channels, requests, err := ssh.NewServerConn(tcp, config)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(requests)
				for incoming := range channels {
					channel, requests, err := incoming.Accept()
					if err != nil {
						return
					}
					go func() {
						defer channel.Close()
						req := <-requests
						var cmd struct{ Command string }
						if req == nil || req.Type != "exec" || ssh.Unmarshal(req.Payload, &cmd) != nil {
							return
						}
						_ = req.Reply(true, nil)
						input, _ := io.ReadAll(channel)
						out, ok := exec(cmd.Command, input)
						_, _ = io.WriteString(channel, out)
						status := uint32(0)
						if !ok {
							status = 1
						}
						_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
					}()
				}
			}()
		}
	}()
	host, value, _ := net.SplitHostPort(listener.Addr().String())
	port, _ := strconv.Atoi(value)
	return host, uint16(port)
}
