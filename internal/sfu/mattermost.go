package sfu

// Mattermost начинает SDP-переговоры сам (сначала только data channel).
// После ответа используются те же комнаты, RTP-треки, порт и модерация, что у сайта.
import (
	"bytes"
	"errors"
	"strings"

	"github.com/pion/webrtc/v4"
	"github.com/vmihailenco/msgpack/v5"
)

type callsPeer struct {
	awaitingOffer bool
	clientLocked  bool
	dc            *webrtc.DataChannel
}

func (s *SFU) JoinAnswerer(roomID, peerID string, signal Signal, onClosed func()) (*Peer, error) {
	return s.join(roomID, peerID, signal, onClosed, true)
}

func (p *Peer) initCalls() {
	p.calls = &callsPeer{awaitingOffer: true}
	p.pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() != "calls-dc" {
			return
		}
		p.mu.Lock()
		p.calls.dc = dc
		p.mu.Unlock()
		dc.OnOpen(p.sendMediaMap)
		dc.OnMessage(func(m webrtc.DataChannelMessage) {
			dec := msgpack.NewDecoder(bytes.NewReader(m.Data))
			mt, err := dec.DecodeInt()
			if err != nil {
				return
			}
			switch mt {
			case 1: // Ping -> Pong (flat MessagePack encoding)
				_ = dc.Send([]byte{2})
			case 7: // lock, used by newer calls clients before adding a track
				p.mu.Lock()
				ok := !p.offering && !p.calls.clientLocked && !p.closed
				if ok {
					p.calls.clientLocked = true
				}
				p.mu.Unlock()
				b, _ := msgpack.Marshal(ok)
				_ = dc.Send(append([]byte{7}, b...))
			case 8: // unlock
				p.mu.Lock()
				p.calls.clientLocked = false
				again := p.needOffer
				p.mu.Unlock()
				if again {
					go p.negotiate()
				}
			}
		})
	})
}

// HandleOffer добавляет клиентские m-line, отвечает и продолжает обычное SFU-пересогласование.
func (p *Peer) HandleOffer(sdp string) error {
	p.mu.Lock()
	if p.calls == nil || p.closed || p.offering {
		p.mu.Unlock()
		return errors.New("RTC: client offer unavailable")
	}
	p.calls.awaitingOffer = true
	p.mu.Unlock()
	if err := p.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: sdp}); err != nil {
		return err
	}
	answer, err := p.pc.CreateAnswer(nil)
	if err != nil {
		return err
	}
	if err = p.pc.SetLocalDescription(answer); err != nil {
		return err
	}
	p.mu.Lock()
	p.calls.awaitingOffer = false
	pending := p.pendingICE
	p.pendingICE = nil
	again := p.needOffer && !p.calls.clientLocked
	p.mu.Unlock()
	for _, c := range pending {
		_ = p.pc.AddICECandidate(c)
	}
	p.signal("rtc-answer", map[string]any{"sdp": answer.SDP})
	p.sendMediaMap()
	if again {
		go p.negotiate()
	}
	return nil
}

// Новые RTCPeer буферизуют входящие треки до получения карты mid -> отправитель.
func (p *Peer) sendMediaMap() {
	p.mu.Lock()
	dc := p.calls.dc
	p.mu.Unlock()
	if dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
		return
	}
	media := map[string]map[string]string{}
	for _, t := range p.pc.GetTransceivers() {
		if sender := t.Sender(); sender != nil && sender.Track() != nil {
			track := sender.Track()
			kind := "voice"
			if track.Kind() == webrtc.RTPCodecTypeVideo {
				kind = "screen"
			}
			media[t.Mid()] = map[string]string{"type": kind, "sender_id": track.StreamID()}
		}
	}
	b, err := msgpack.Marshal(media)
	if err == nil {
		_ = dc.Send(append([]byte{9}, b...))
	}
}

// Calls не использует фиксированные m-line сайта: аудио определяем по типу трека.
func callsTrackLabel(remote *webrtc.TrackRemote) string {
	if remote.Kind() == webrtc.RTPCodecTypeAudio {
		return "audio"
	}
	if strings.Contains(strings.ToLower(remote.ID()), "camera") {
		return "camera"
	}
	return "screen"
}
