package app

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/vmihailenco/msgpack/v5"
	"zalupa228local/internal/sfu"
	"zalupa228local/internal/store"
)

type mmFixture struct {
	h      *Hub
	g      *mattermost
	server *httptest.Server
	st     *store.Store
}

func newMMFixture(t *testing.T) *mmFixture {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.LocalAddr().(*net.UDPAddr).Port
	_ = ln.Close()
	media, err := sfu.New(sfu.Config{Port: port, PublicIPs: func() []string { return []string{"127.0.0.1"} }})
	if err != nil {
		t.Fatal(err)
	}
	h := NewHub(Options{Store: st, SFU: media, ServerName: "Test", UploadDir: dir, MaxUploadBytes: 1 << 20})
	handler, closeMM := h.MattermostHandler()
	g := handler.(*mattermost)
	mux := http.NewServeMux()
	mux.Handle("/api/v4/", handler)
	mux.Handle("/plugins/com.mattermost.calls/", handler)
	mux.HandleFunc("/ws", h.ServeWS)
	f := &mmFixture{h: h, g: g, server: httptest.NewServer(mux), st: st}
	t.Cleanup(func() {
		closeMM()
		f.server.Close()
		h.mu.Lock()
		var sessions []*session
		for _, s := range h.sessions {
			sessions = append(sessions, s)
		}
		h.mu.Unlock()
		for _, s := range sessions {
			s.stop()
		}
		_ = st.Close()
	})
	return f
}
func (f *mmFixture) request(t *testing.T, method, path, token string, body any, want int) json.RawMessage {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, f.server.URL+path, r)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != want {
		t.Fatalf("%s %s: status %d, want %d: %s", method, path, res.StatusCode, want, b)
	}
	return b
}
func (f *mmFixture) login(t *testing.T, nick, key string) (string, string) {
	t.Helper()
	b, _ := json.Marshal(mmObject{"login_id": nick, "password": key, "device_id": "test-device-" + nick})
	res, err := http.Post(f.server.URL+"/api/v4/users/login", "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		t.Fatalf("login: %d %s", res.StatusCode, raw)
	}
	var user mmObject
	_ = json.Unmarshal(raw, &user)
	token := res.Header.Get("Token")
	if token == "" {
		t.Fatal("missing token")
	}
	return token, mmString(user, "id")
}
func (f *mmFixture) socket(t *testing.T, token string) *websocket.Conn {
	t.Helper()
	header := http.Header{"Authorization": []string{"Bearer " + token}}
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(f.server.URL, "http")+"/api/v4/websocket", header)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}
func mmReadEvent(t *testing.T, conn *websocket.Conn, event string) mmObject {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		var m mmObject
		if err := conn.ReadJSON(&m); err != nil {
			t.Fatalf("waiting %s: %v", event, err)
		}
		if mmString(m, "event") == event {
			return m
		}
	}
}

func TestMattermostMobileBootstrapAndSharedChat(t *testing.T) {
	f := newMMFixture(t)
	f.request(t, "GET", "/api/v4/users/me", "", nil, 401)
	f.request(t, "GET", "/api/v4/system/ping", "", nil, 200)
	f.request(t, "GET", "/api/v4/config/client?format=old", "", nil, 200)
	token, uid := f.login(t, "Телефон", "-")
	f.request(t, "POST", "/api/v4/users/login", "", mmObject{"login_id": "Телефон", "password": "-", "device_id": "test-device-Телефон"}, 401)
	for _, path := range []string{"/users/me", "/users/me/teams", "/users/me/teams/members", "/users/me/teams/" + mmTeam + "/channels", "/users/me/teams/" + mmTeam + "/channels/members", "/users/" + uid + "/teams/" + mmTeam + "/channels/categories", "/users/me/preferences"} {
		f.request(t, "GET", "/api/v4"+path, token, nil, 200)
	}
	f.request(t, "POST", "/api/v4/roles/names", token, []string{"system_user", "team_user", "channel_user"}, 200)
	ws := f.socket(t, token)
	mmReadEvent(t, ws, "hello")
	chs, _ := f.st.Channels(context.Background())
	var textID int64
	for _, ch := range chs {
		if ch.Kind == "text" {
			textID = ch.ID
			break
		}
	}
	cid := mmID('c', textID)
	b := f.request(t, "POST", "/api/v4/posts", token, mmObject{"channel_id": cid, "message": "с телефона", "pending_post_id": "mobile-pending"}, 201)
	var p mmObject
	_ = json.Unmarshal(b, &p)
	if p["user_id"] != uid || p["pending_post_id"] != "mobile-pending" {
		t.Fatal(string(b))
	}
	stored, err := f.st.Message(context.Background(), mmNumber(mmString(p, "id"), 'p'))
	if err != nil || stored.Author != "Телефон" || stored.Text != "с телефона" {
		t.Fatalf("not in shared store: %+v %v", stored, err)
	}
	e := mmReadEvent(t, ws, "posted")
	data := e["data"].(map[string]any)
	var realtime mmObject
	_ = json.Unmarshal([]byte(mmString(data, "post")), &realtime)
	if realtime["id"] != p["id"] {
		t.Fatal(e)
	}
	// Native z228 WebSocket sees and writes the same history.
	native, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(f.server.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer native.Close()
	_ = native.WriteJSON(mmObject{"type": "hello", "nickname": "Браузер", "clientId": "browser-device"})
	for {
		var v mmObject
		if err := native.ReadJSON(&v); err != nil {
			t.Fatal(err)
		}
		if v["type"] == "ready" {
			break
		}
	}
	_ = native.WriteJSON(mmObject{"type": "send", "channelId": textID, "text": "с сайта"})
	e = mmReadEvent(t, ws, "posted")
	data = e["data"].(map[string]any)
	_ = json.Unmarshal([]byte(mmString(data, "post")), &realtime)
	if realtime["message"] != "с сайта" {
		t.Fatal(e)
	}
	f.request(t, "PUT", "/api/v4/posts/"+mmString(p, "id")+"/patch", token, mmObject{"message": "исправлено"}, 200)
	f.request(t, "DELETE", "/api/v4/posts/"+mmString(p, "id"), token, nil, 200)
	if _, err := f.st.Message(context.Background(), stored.ID); err != store.ErrNotFound {
		t.Fatalf("delete: %v", err)
	}
	f.request(t, "GET", "/api/v4/channels/"+cid+"/posts", token, nil, 200)
	f.request(t, "POST", "/api/v4/users/logout", token, mmObject{}, 200)
	f.request(t, "GET", "/api/v4/users/me", token, nil, 401)
}

func TestMattermostReusesInvitesBansAndPrivateChannelACL(t *testing.T) {
	f := newMMFixture(t)
	ctx := context.Background()
	if err := f.st.CreateInvite(ctx, "mobile-key", "", "admin", 1, 0); err != nil {
		t.Fatal(err)
	}
	f.request(t, "POST", "/api/v4/users/login", "", mmObject{"login_id": "bad", "password": "wrong"}, 401)
	token, _ := f.login(t, "Allowed", "mobile-key")
	f.request(t, "POST", "/api/v4/users/login", "", mmObject{"login_id": "Other", "password": "mobile-key", "device_id": "different"}, 401)
	dm, err := f.st.OpenDM(ctx, "Alice", "Bob")
	if err != nil {
		t.Fatal(err)
	}
	p, err := f.st.CreateMessage(ctx, dm, "Alice", "secret", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.request(t, "GET", "/api/v4/channels/"+mmID('c', dm)+"/posts", token, nil, 404)
	f.request(t, "GET", "/api/v4/posts/"+mmID('p', p.ID), token, nil, 404)
	f.request(t, "POST", "/api/v4/posts", token, mmObject{"channel_id": mmID('c', dm), "message": "intruder"}, 400)
	if err := f.st.AddBan(ctx, "Banned", "", "admin"); err != nil {
		t.Fatal(err)
	}
	f.request(t, "POST", "/api/v4/users/login", "", mmObject{"login_id": "Banned", "password": "mobile-key"}, 401)
	// Revoking the original invitation also invalidates the bearer session.
	f.g.mu.Lock()
	ms := f.g.sessions[token]
	f.g.mu.Unlock()
	admin := &session{hub: f.h, nickname: "admin", admin: true, out: make(chan []byte, 512), done: make(chan struct{})}
	f.h.handleInvites(admin, &inMsg{Type: "invite-delete", Text: "mobile-key"})
	select {
	case <-ms.s.done:
	case <-time.After(4 * time.Second):
		t.Fatal("session did not close")
	}
	f.request(t, "GET", "/api/v4/users/me", token, nil, 401)
}

func TestMattermostBinarySDP(t *testing.T) {
	var compressed bytes.Buffer
	z := zlib.NewWriter(&compressed)
	_, _ = z.Write([]byte(`{"type":"offer","sdp":"v=0"}`))
	_ = z.Close()
	b, err := msgpack.Marshal(mmObject{"action": mmCalls + "sdp", "seq": 2, "data": mmObject{"data": compressed.Bytes()}})
	if err != nil {
		t.Fatal(err)
	}
	a, err := mmReadAction(websocket.BinaryMessage, b)
	if err != nil || a.Action != mmCalls+"sdp" || mmActionString(a, "data") != `{"type":"offer","sdp":"v=0"}` {
		t.Fatalf("%+v %v", a, err)
	}
	if _, err := mmReadAction(websocket.BinaryMessage, []byte{0xc1}); err == nil {
		t.Fatal("accepted invalid MessagePack")
	}
	compressed.Reset()
	z = zlib.NewWriter(&compressed)
	_, _ = z.Write(bytes.Repeat([]byte{'x'}, (1<<20)+1))
	_ = z.Close()
	b, _ = msgpack.Marshal(mmObject{"action": mmCalls + "sdp", "seq": 3, "data": mmObject{"data": compressed.Bytes()}})
	if _, err := mmReadAction(websocket.BinaryMessage, b); err == nil {
		t.Fatal("accepted oversized decompressed SDP")
	}
}

func TestMattermostCallsReconnectKeepsPeer(t *testing.T) {
	f := newMMFixture(t)
	token, _ := f.login(t, "Reconnect", "-")
	channels, _ := f.st.Channels(context.Background())
	var channel int64
	for _, ch := range channels {
		if ch.Kind == "voice" {
			channel = ch.ID
			break
		}
	}
	first := f.socket(t, token)
	hello := mmReadEvent(t, first, "hello")
	id := mmString(hello["data"].(map[string]any), "connection_id")
	_ = first.WriteJSON(mmObject{"action": mmCalls + "join", "seq": 1, "data": mmObject{"channelID": mmID('c', channel)}})
	mmReadEvent(t, first, mmCalls+"join")
	f.g.mu.Lock()
	ms := f.g.sessions[token]
	f.g.mu.Unlock()
	f.h.mu.Lock()
	original := ms.s.peer
	f.h.mu.Unlock()
	_ = first.Close()
	next := f.socket(t, token)
	mmReadEvent(t, next, "hello")
	_ = next.WriteJSON(mmObject{"action": mmCalls + "reconnect", "seq": 2, "data": mmObject{"originalConnID": id, "prevConnID": id}})
	_ = next.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		var m mmObject
		if err := next.ReadJSON(&m); err != nil {
			t.Fatal(err)
		}
		if seq, _ := m["seq_reply"].(float64); seq == 2 {
			if m["status"] != "OK" {
				t.Fatal(m)
			}
			break
		}
	}
	f.h.mu.Lock()
	same := ms.s.peer == original && ms.s.voiceChannel == channel
	f.h.mu.Unlock()
	if !same {
		t.Fatal("reconnect replaced the SFU peer or left the room")
	}
	ms.mu.Lock()
	sameID := ms.call != nil && ms.call.voiceID == id
	ms.mu.Unlock()
	if !sameID {
		t.Fatal("reconnect lost original Calls session ID")
	}
}

// Настоящие WebRTC + RTP через мобильный сигналинг: микрофон двух мобильных
// участников попадает в одну существующую комнату SFU.
func TestMattermostCallsRTP(t *testing.T) {
	f := newMMFixture(t)
	chs, _ := f.st.Channels(context.Background())
	var channel int64
	for _, ch := range chs {
		if ch.Kind == "voice" {
			channel = ch.ID
			break
		}
	}
	a, _ := f.login(t, "CallerA", "-")
	b, _ := f.login(t, "CallerB", "-")
	callerA := newMMRTCClient(t, f, a, channel)
	callerB := newMMRTCClient(t, f, b, channel)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(15 * time.Second)
	var seq uint16
	for {
		select {
		case <-callerB.received:
			return
		case <-ticker.C:
			seq++
			_ = callerA.track.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: uint32(seq) * 960, SSRC: 1234}, Payload: []byte{0xf8, 0xff, 0xfe}})
		case <-deadline:
			t.Fatal("no audio RTP from mobile A to mobile B")
		}
	}
}

type mmRTCClient struct {
	track    *webrtc.TrackLocalStaticRTP
	received chan struct{}
}

func newMMRTCClient(t *testing.T, f *mmFixture, token string, channel int64) *mmRTCClient {
	t.Helper()
	conn := f.socket(t, token)
	mmReadEvent(t, conn, "hello")
	if err := conn.WriteJSON(mmObject{"action": mmCalls + "join", "seq": 1, "data": mmObject{"channelID": mmID('c', channel)}}); err != nil {
		t.Fatal(err)
	}
	mmReadEvent(t, conn, mmCalls+"join")
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	_, err = pc.CreateDataChannel("calls-dc", nil)
	if err != nil {
		t.Fatal(err)
	}
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2}, "mic", "mobile")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := pc.AddTrack(track)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, 1500)
		for {
			if _, _, err := sender.Read(buf); err != nil {
				return
			}
		}
	}()
	c := &mmRTCClient{track: track, received: make(chan struct{}, 1)}
	pc.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if _, _, err := remote.ReadRTP(); err == nil {
			select {
			case c.received <- struct{}{}:
			default:
			}
		}
	})
	// Serialize all writes (the WebSocket library permits one writer).
	var writeMu sync.Mutex
	write := func(v any) { writeMu.Lock(); defer writeMu.Unlock(); _ = conn.WriteJSON(v) }
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			write(mmObject{"action": mmCalls + "ice", "seq": 3, "data": mmObject{"data": mmMarshal(c.ToJSON())}})
		}
	})
	go func() {
		for {
			var e mmObject
			if conn.ReadJSON(&e) != nil {
				return
			}
			if mmString(e, "event") != mmCalls+"signal" {
				continue
			}
			data, _ := e["data"].(map[string]any)
			var m struct {
				Type      string                  `json:"type"`
				SDP       string                  `json:"sdp"`
				Candidate webrtc.ICECandidateInit `json:"candidate"`
			}
			_ = json.Unmarshal([]byte(mmString(data, "data")), &m)
			switch m.Type {
			case "candidate":
				if pc.RemoteDescription() != nil {
					_ = pc.AddICECandidate(m.Candidate)
				}
			case "answer":
				if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: m.SDP}); err != nil {
					t.Errorf("mobile answer: %v", err)
				}
			case "offer":
				if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: m.SDP}); err != nil {
					t.Errorf("mobile offer: %v", err)
					return
				}
				answer, err := pc.CreateAnswer(nil)
				if err == nil {
					err = pc.SetLocalDescription(answer)
				}
				if err != nil {
					t.Errorf("mobile renegotiation: %v", err)
					return
				}
				write(mmObject{"action": mmCalls + "sdp", "seq": 4, "data": mmObject{"data": mmMarshal(answer)}})
			}
		}
	}()
	offer, err := pc.CreateOffer(nil)
	if err == nil {
		err = pc.SetLocalDescription(offer)
	}
	if err != nil {
		t.Fatal(err)
	}
	<-webrtc.GatheringCompletePromise(pc)
	var compressed bytes.Buffer
	z := zlib.NewWriter(&compressed)
	_, _ = z.Write([]byte(mmMarshal(pc.LocalDescription())))
	_ = z.Close()
	packet, _ := msgpack.Marshal(mmObject{"action": mmCalls + "sdp", "seq": 2, "data": mmObject{"data": compressed.Bytes()}})
	writeMu.Lock()
	err = conn.WriteMessage(websocket.BinaryMessage, packet)
	writeMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return c
}
