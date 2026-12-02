package sfu

import "github.com/pion/rtp"

const audioLevelURI = "urn:ietf:params:rtp-hdrext:ssrc-audio-level"

type AudioMode uint32

const (
	AudioNormal AudioMode = iota
	AudioMuted
	AudioHum
)

// Four 2.5 ms mono CELT frames from a 100 Hz synthetic hum with harmonics,
// encoded with libopus in low-delay CBR mode. Each row omits its shared TOC byte.
var humFrames = [...]string{
	"\x10\xc8\x9f\x52\x39\x7a\x77\x1b\xa6",
	"\x0e\x3d\x51\x37\xb0\x36\x60\x8d\xc8",
	"\x73\xc9\x36\xd2\x41\xd1\xfa\x6c\xe7",
	"\x61\x47\x1b\x68\x8d\x49\xec\x00\x68",
}

// RFC 6716 allows up to 120 ms per Opus packet. Pack equally sized frames
// so the replacement occupies exactly the original RTP playback duration.
var humPackets = func() [49][len(humFrames)][]byte {
	var packets [49][len(humFrames)][]byte
	for phase := range humFrames {
		packets[1][phase] = append([]byte{0xa0}, humFrames[phase]...)
		for count := 2; count < len(packets); count++ {
			packet := make([]byte, 2, 2+count*len(humFrames[0]))
			packet[0], packet[1] = 0xa3, byte(count)
			for i := 0; i < count; i++ {
				packet = append(packet, humFrames[(phase+i)%len(humFrames)]...)
			}
			packets[count][phase] = packet
		}
	}
	return packets
}()

func opusDurationUnits(payload []byte) int {
	if len(payload) < 2 {
		return 0
	}
	config := payload[0] >> 3
	var frame int
	switch {
	case config >= 16:
		frame = 1 << (config & 3)
	case config >= 12:
		frame = 4 << (config & 1)
	default:
		frame = [...]int{4, 8, 16, 24}[config&3]
	}
	frames := 1
	switch payload[0] & 3 {
	case 1, 2:
		frames = 2
	case 3:
		frames = int(payload[1] & 63)
	}
	if duration := frame * frames; duration < len(humPackets) {
		return duration
	}
	return 0
}

func humReplacement(raw []byte, levelID uint8) *rtp.Packet {
	var pkt rtp.Packet
	if err := pkt.Unmarshal(raw); err != nil {
		return nil
	}
	level := pkt.GetExtension(levelID)
	if len(level) == 1 && level[0]&0x7f > 55 {
		return nil
	}
	if len(level) != 1 && len(pkt.Payload) <= 3 {
		return nil // common Opus DTX packets when no audio level was negotiated
	}
	units := opusDurationUnits(pkt.Payload)
	if units == 0 {
		return nil
	}
	return &rtp.Packet{
		Header: rtp.Header{
			Version: 2, PayloadType: pkt.PayloadType, Marker: pkt.Marker,
			SequenceNumber: pkt.SequenceNumber, Timestamp: pkt.Timestamp, SSRC: pkt.SSRC,
		},
		Payload: humPackets[units][(pkt.Timestamp/120)%uint32(len(humFrames))],
	}
}
