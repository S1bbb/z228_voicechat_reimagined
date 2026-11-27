// z228-selfhost — помощник Windows-приложения. Принимает запрос по stdin и возвращает JSON по stdout.
package main

import (
	"bytes"
	"crypto/x509"
	_ "embed"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"zalupa228local/internal/cert"
)

//go:embed install.sh
var installScript string

//go:embed z228.service
var serviceUnit string

const httpsPort = "3443"

type request struct {
	Host        string `json:"host"`
	Port        uint16 `json:"port"`
	Fingerprint string `json:"fingerprint"`
	User        string `json:"user"`
	Password    string `json:"password"`
	PrivateKey  string `json:"privateKey"`
	Passphrase  string `json:"passphrase"`
}

type response struct {
	Fingerprint   string `json:"fingerprint,omitempty"`
	Invite        string `json:"invite,omitempty"`
	AdminPassword string `json:"adminPassword,omitempty"`
	Error         string `json:"error,omitempty"`
}

var (
	dnsHost    = regexp.MustCompile(`(?i)^[a-z0-9](?:[a-z0-9.-]{0,251}[a-z0-9])?$`)
	stagePath  = regexp.MustCompile(`^/tmp/z228-selfhost\.[a-zA-Z0-9]{8}$`)
	passFormat = regexp.MustCompile(`^[0-9a-f]{48}$`)
	probeDone  = errors.New("SSH host key received")
)

func main() {
	var req request
	var res response
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 128<<10)).Decode(&req); err != nil {
		res.Error = "Не удалось прочитать параметры установки."
	} else if executable, err := os.Executable(); err != nil {
		res.Error = "Не удалось определить папку установщика z228."
	} else {
		res, err = run(req, filepath.Dir(executable))
		if err != nil {
			res.Error = err.Error()
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(res)
}

func run(req request, assets string) (response, error) {
	host := strings.TrimSpace(req.Host)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if req.Port == 0 || (net.ParseIP(host) == nil && !dnsHost.MatchString(host)) {
		return response{}, errors.New("Введите IP-адрес или домен и SSH-порт от 1 до 65535.")
	}
	address := net.JoinHostPort(host, strconv.Itoa(int(req.Port)))
	sshConfig := &ssh.ClientConfig{User: strings.TrimSpace(req.User)}
	var fingerprint string
	sshConfig.HostKeyCallback = func(_ string, _ net.Addr, key ssh.PublicKey) error {
		fingerprint = ssh.FingerprintSHA256(key)
		switch {
		case req.Fingerprint == "":
			return probeDone
		case req.Fingerprint != fingerprint:
			return errors.New("SSH-отпечаток изменился. Проверьте адрес и ключ VPS.")
		default:
			return nil
		}
	}
	if req.Fingerprint == "" {
		sshConfig.User = "z228" // Обмен ключами завершается до аутентификации.
	} else {
		if sshConfig.User == "" || strings.ContainsAny(sshConfig.User, "\r\n\x00") {
			return response{}, errors.New("Введите имя пользователя SSH.")
		}
		auth, err := sshAuth(req)
		if err != nil {
			return response{}, err
		}
		sshConfig.Auth = []ssh.AuthMethod{auth}
	}
	conn, err := net.DialTimeout("tcp", address, 8*time.Second)
	if err != nil {
		return response{}, fmt.Errorf("Не удалось подключиться к SSH: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	sshConn, channels, requests, err := ssh.NewClientConn(conn, address, sshConfig)
	if req.Fingerprint == "" && errors.Is(err, probeDone) {
		return response{Fingerprint: fingerprint}, nil
	}
	if err != nil {
		return response{}, fmt.Errorf("Ошибка SSH: %w", err)
	}
	_ = conn.SetDeadline(time.Now().Add(3 * time.Minute))
	client := ssh.NewClient(sshConn, channels, requests)
	defer client.Close()
	return install(client, host, req.Password, assets)
}

func sshAuth(req request) (ssh.AuthMethod, error) {
	if req.PrivateKey != "" {
		key, err := ssh.ParsePrivateKey([]byte(req.PrivateKey))
		var encrypted *ssh.PassphraseMissingError
		if errors.As(err, &encrypted) && req.Passphrase != "" {
			key, err = ssh.ParsePrivateKeyWithPassphrase([]byte(req.PrivateKey), []byte(req.Passphrase))
		}
		if err != nil {
			return nil, errors.New("Проверьте закрытый SSH-ключ и парольную фразу.")
		}
		return ssh.PublicKeys(key), nil
	}
	if req.Password == "" || strings.ContainsAny(req.Password, "\r\n\x00") {
		return nil, errors.New("Введите пароль SSH или закрытый ключ.")
	}
	return ssh.Password(req.Password), nil
}

func install(client *ssh.Client, host, password, assets string) (response, error) {
	platform, err := remote(client, "uname -sm; id -u", nil)
	if err != nil {
		return response{}, err
	}
	lines := strings.Fields(platform)
	if len(lines) != 3 || lines[0] != "Linux" || (lines[1] != "x86_64" && lines[1] != "aarch64") {
		return response{}, errors.New("Нужен Linux с systemd на x86-64 или ARM64.")
	}
	arch := "amd64"
	if lines[1] == "aarch64" {
		arch = "arm64"
	}
	binary, err := os.Open(filepath.Join(assets, "z228-linux-"+arch))
	if err != nil {
		return response{}, errors.New("В установщике приложения отсутствует серверная часть.")
	}
	defer binary.Close()
	stage, err := remote(client, "mktemp -d /tmp/z228-selfhost.XXXXXXXX", nil)
	if err != nil {
		return response{}, err
	}
	if !stagePath.MatchString(stage) {
		return response{}, errors.New("VPS вернул некорректный путь временного каталога.")
	}
	defer func() {
		_, _ = remote(client, "rm -rf -- "+stage, nil)
	}()
	for _, file := range []struct {
		name    string
		content io.Reader
	}{
		{"install.sh", strings.NewReader(installScript)},
		{"z228.service", strings.NewReader(serviceUnit)},
		{"z228", binary},
	} {
		if _, err := remote(client, "umask 077; cat > "+stage+"/"+file.name, file.content); err != nil {
			return response{}, fmt.Errorf("Не удалось загрузить серверную часть: %w", err)
		}
	}
	command := "bash " + stage + "/install.sh " + stage
	var stdin io.Reader
	if lines[2] != "0" {
		if password == "" {
			command = "sudo -n " + command
		} else {
			command = "sudo -S -p '' " + command
			stdin = strings.NewReader(password + "\n")
		}
	}
	output, err := remote(client, command, stdin)
	if err != nil {
		return response{}, fmt.Errorf("Установка z228: %w", err)
	}
	return serverInvite(output, host)
}

func remote(client *ssh.Client, command string, stdin io.Reader) (string, error) {
	session, err := client.NewSession()
	if err != nil {
		return "", fmt.Errorf("SSH-сессия: %w", err)
	}
	defer session.Close()
	var stdout, stderr bytes.Buffer
	session.Stdin, session.Stdout, session.Stderr = stdin, &stdout, &stderr
	if err := session.Run(command); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	return strings.TrimSpace(stdout.String()), nil
}

func serverInvite(output, host string) (response, error) {
	access, rest, _ := strings.Cut(output, "\n")
	admin, certificate, _ := strings.Cut(rest, "\n")
	access = strings.TrimPrefix(access, "SERVER_PASSWORD=")
	admin = strings.TrimPrefix(admin, "ADMIN_PASSWORD=")
	block, _ := pem.Decode([]byte(certificate))
	if !passFormat.MatchString(access) || !passFormat.MatchString(admin) || block == nil || block.Type != "CERTIFICATE" {
		return response{}, errors.New("VPS не вернул данные для входа в z228.")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return response{}, errors.New("VPS вернул повреждённый сертификат z228.")
	}
	invite := url.URL{Scheme: "z228", Host: net.JoinHostPort(host, httpsPort), Path: "/"}
	invite.RawQuery = url.Values{"fp": {cert.SPKIPin(leaf)}, "k": {access}}.Encode()
	return response{Invite: invite.String(), AdminPassword: admin}, nil
}
