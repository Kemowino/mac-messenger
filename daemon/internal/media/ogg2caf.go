package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
)

// OggOpusToCAF remuxes an Ogg container carrying Opus packets (WhatsApp voice notes)
// into an Apple Core Audio Format (.caf) container so macOS AVAudioPlayer / CoreAudio
// decodes and plays it natively with zero external dependencies.
func OggOpusToCAF(oggData []byte) ([]byte, error) {
	packets, err := extractOggPackets(oggData)
	if err != nil {
		return nil, err
	}
	if len(packets) < 3 {
		return nil, errors.New("ogg2caf: not enough packets for Opus stream")
	}

	head := packets[0]
	if len(head) < 19 || string(head[0:8]) != "OpusHead" {
		return nil, errors.New("ogg2caf: missing OpusHead header")
	}
	channels := uint32(head[9])
	if channels == 0 {
		channels = 1
	}
	preSkip := int32(binary.LittleEndian.Uint16(head[10:12]))

	// Packet 1 is OpusTags; packets[2:] are raw Opus audio frames.
	audioPackets := make([][]byte, 0, len(packets)-2)
	frameCounts := make([]uint64, 0, len(packets)-2)
	var totalFrames int64

	for _, pkt := range packets[2:] {
		if len(pkt) == 0 {
			continue
		}
		if len(pkt) >= 8 && string(pkt[0:8]) == "OpusTags" {
			continue
		}
		frames := opusPacketFrames48k(pkt)
		if frames <= 0 {
			continue
		}
		audioPackets = append(audioPackets, pkt)
		frameCounts = append(frameCounts, uint64(frames))
		totalFrames += int64(frames)
	}

	if len(audioPackets) == 0 {
		return nil, errors.New("ogg2caf: no audio packets found")
	}

	validFrames := totalFrames - int64(preSkip)
	if validFrames < 0 {
		validFrames = totalFrames
	}

	var out bytes.Buffer
	// 1. CAF File Header (8 bytes)
	out.WriteString("caff")
	_ = binary.Write(&out, binary.BigEndian, uint16(1)) // version
	_ = binary.Write(&out, binary.BigEndian, uint16(0)) // flags

	// 2. Audio Description Chunk ("desc", 32-byte payload)
	out.WriteString("desc")
	_ = binary.Write(&out, binary.BigEndian, int64(32))
	_ = binary.Write(&out, binary.BigEndian, math.Float64bits(48000.0)) // Opus always decodes at 48kHz
	out.WriteString("opus")                                             // kAudioFormatOpus
	_ = binary.Write(&out, binary.BigEndian, uint32(0))                 // mFormatFlags
	_ = binary.Write(&out, binary.BigEndian, uint32(0))                 // mBytesPerPacket (VBR)
	_ = binary.Write(&out, binary.BigEndian, uint32(0))                 // mFramesPerPacket (variable -> in pakt)
	_ = binary.Write(&out, binary.BigEndian, channels)                  // mChannelsPerFrame
	_ = binary.Write(&out, binary.BigEndian, uint32(0))                 // mBitsPerChannel

	// 3. Packet Table Chunk ("pakt")
	var paktBody bytes.Buffer
	_ = binary.Write(&paktBody, binary.BigEndian, int64(len(audioPackets)))
	_ = binary.Write(&paktBody, binary.BigEndian, validFrames)
	_ = binary.Write(&paktBody, binary.BigEndian, preSkip)
	_ = binary.Write(&paktBody, binary.BigEndian, int32(0)) // mRemainderFrames
	for i, pkt := range audioPackets {
		writeCAFVarint(&paktBody, uint64(len(pkt)))
		writeCAFVarint(&paktBody, frameCounts[i])
	}
	out.WriteString("pakt")
	_ = binary.Write(&out, binary.BigEndian, int64(paktBody.Len()))
	out.Write(paktBody.Bytes())

	// 4. Audio Data Chunk ("data")
	var rawSize int64 = 4 // mEditCount (uint32)
	for _, pkt := range audioPackets {
		rawSize += int64(len(pkt))
	}
	out.WriteString("data")
	_ = binary.Write(&out, binary.BigEndian, rawSize)
	_ = binary.Write(&out, binary.BigEndian, uint32(0)) // mEditCount
	for _, pkt := range audioPackets {
		out.Write(pkt)
	}

	return out.Bytes(), nil
}

func extractOggPackets(data []byte) ([][]byte, error) {
	var packets [][]byte
	var current []byte
	pos := 0
	for pos+27 <= len(data) {
		if string(data[pos:pos+4]) != "OggS" {
			// Scan forward to next OggS sync marker if needed
			idx := bytes.Index(data[pos:], []byte("OggS"))
			if idx < 0 {
				break
			}
			pos += idx
			if pos+27 > len(data) {
				break
			}
		}
		segCount := int(data[pos+26])
		headerEnd := pos + 27 + segCount
		if headerEnd > len(data) {
			break
		}
		segTable := data[pos+27 : headerEnd]
		bodyPos := headerEnd
		for _, segLen := range segTable {
			l := int(segLen)
			if bodyPos+l > len(data) {
				return packets, nil
			}
			current = append(current, data[bodyPos:bodyPos+l]...)
			bodyPos += l
			if l < 255 {
				pkt := make([]byte, len(current))
				copy(pkt, current)
				packets = append(packets, pkt)
				current = current[:0]
			}
		}
		pos = bodyPos
	}
	if len(current) > 0 {
		pkt := make([]byte, len(current))
		copy(pkt, current)
		packets = append(packets, pkt)
	}
	return packets, nil
}

// opusPacketFrames48k computes the number of 48kHz PCM samples in an Opus packet per RFC 6716 Section 3.1.
func opusPacketFrames48k(pkt []byte) int {
	if len(pkt) == 0 {
		return 0
	}
	toc := pkt[0]
	config := int(toc >> 3)
	code := toc & 0x03

	var frameSamples int
	switch {
	case config <= 11: // SILK
		switch config % 4 {
		case 0:
			frameSamples = 480 // 10ms
		case 1:
			frameSamples = 960 // 20ms
		case 2:
			frameSamples = 1920 // 40ms
		case 3:
			frameSamples = 2880 // 60ms
		}
	case config <= 15: // Hybrid
		if config%2 == 0 {
			frameSamples = 480 // 10ms
		} else {
			frameSamples = 960 // 20ms
		}
	default: // CELT (16..31)
		switch config % 4 {
		case 0:
			frameSamples = 120 // 2.5ms
		case 1:
			frameSamples = 240 // 5ms
		case 2:
			frameSamples = 480 // 10ms
		case 3:
			frameSamples = 960 // 20ms
		}
	}

	var frameCount int
	switch code {
	case 0:
		frameCount = 1
	case 1, 2:
		frameCount = 2
	case 3:
		if len(pkt) < 2 {
			return 0
		}
		frameCount = int(pkt[1] & 0x3F)
	}
	return frameSamples * frameCount
}

func writeCAFVarint(buf *bytes.Buffer, v uint64) {
	var tmp [10]byte
	n := 0
	tmp[n] = byte(v & 0x7F)
	v >>= 7
	n++
	for v > 0 {
		tmp[n] = byte((v & 0x7F) | 0x80)
		v >>= 7
		n++
	}
	for i := n - 1; i >= 0; i-- {
		buf.WriteByte(tmp[i])
	}
}
