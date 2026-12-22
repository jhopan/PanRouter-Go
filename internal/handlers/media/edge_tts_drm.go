package media

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/bits"
	"strings"
	"time"
)

// Edge Read Aloud DRM token (Sec-MS-GEC v2). Port of rany2/edge-tts drm.py;
// the service rejects the old single-SHA256 token with 403.
const (
	edgeTrustedClientToken = "6A5AA1D4EAFF4E9FB37E23D68491D6F4"
	edgeChromiumVersion    = "143.0.3650.75"
	edgeChromiumMajor      = "143"
	edgeSecMSGECVersion    = "2-143.0.3650.75"
	edgeWinEpoch           = 11644473600
	edgeTicksPerSecond     = 10000000
)

var (
	edgeSHA256Initial = [8]uint32{
		0x6A09E667, 0xBB67AE85, 0x3C6EF372, 0xA54FF53A,
		0x510E527F, 0x9B05688C, 0x1F83D9AB, 0x5BE0CD19,
	}
	edgeSHA256State = [8]uint32{
		0xFD9FBEA2, 0x91243CE7, 0xBE499094, 0xCD2E1E0A,
		0x6C006F49, 0x04BD35AB, 0xFEB0A7E4, 0x03EFFBD2,
	}
	edgeSHA256Schedule = [14]uint32{
		0xEB24BF9E, 0x1558691F, 0xA0C09EE2, 0x0CFA32BA,
		0xA622EE8C, 0xD1DD9491, 0xC0DD25A0, 0xF9E70AB6,
		0xF0C31573, 0x7058CE4E, 0x7188E606, 0x00E5AB33,
		0xD258B060, 0x72766564,
	}
	edgeSHA256RoundConstants = [64]uint32{
		0x428A2F98, 0x71374491, 0xB5C0FBCF, 0xE9B5DBA5,
		0x3956C25B, 0x59F111F1, 0x923F82A4, 0xAB1C5ED5,
		0xD807AA98, 0x12835B01, 0x243185BE, 0x550C7DC3,
		0x72BE5D74, 0x80DEB1FE, 0x9BDC06A7, 0xC19BF174,
		0xE49B69C1, 0xEFBE4786, 0x0FC19DC6, 0x240CA1CC,
		0x2DE92C6F, 0x4A7484AA, 0x5CB0A9DC, 0x76F988DA,
		0x983E5152, 0xA831C66D, 0xB00327C8, 0xBF597FC7,
		0xC6E00BF3, 0xD5A79147, 0x06CA6351, 0x14292967,
		0x27B70A85, 0x2E1B2138, 0x4D2C6DFC, 0x53380D13,
		0x650A7354, 0x766A0ABB, 0x81C2C92E, 0x92722C85,
		0xA2BFE8A1, 0xA81A664B, 0xC24B8B70, 0xC76C51A3,
		0xD192E819, 0xD6990624, 0xF40E3585, 0x106AA070,
		0x19A4C116, 0x1E376C08, 0x2748774C, 0x34B0BCB5,
		0x391C0CB3, 0x4ED8AA4A, 0x5B9CCA4F, 0x682E6FF3,
		0x748F82EE, 0x78A5636F, 0x84C87814, 0x8CC70208,
		0x90BEFFFA, 0xA4506CEB, 0xBEF9A3F7, 0xC67178F2,
	}
	edgeSHA256BlockConstants = func() [64]uint32 {
		out := edgeSHA256RoundConstants
		out[14] = 0xC9DC06A7
		return out
	}()
	edgeSHA256Adjustment       uint32 = 0xC9DC06A7
	edgeSHA256Sigma0Adjustment uint32 = 0x059C0B80
	edgeSHA256Sigma1Adjustment uint32 = 0x000B92C0
	edgeCS64Coefficients              = [][2]uint32{
		{0xE82E91B1, 0xB32700D0},
		{0x44DE24C6, 0x88DFF51D},
		{0x3BEB65BC, 0x29514038},
		{0xC89C5933, 0xB328CBDF},
		{0x8D1EC211, 0xD405B4D5},
		{0x314EF5D5, 0x26E55F3C},
		{0xE92491B1, 0x607801C6},
		{0xF0A5B9D5, 0x82B2C1FB},
		{0x06064CF3, 0xFA51A3DA},
		{0xDA79FA60, 0x207CC464},
		{0xBED20560, 0x3C3C74F3},
		{0x89F9C9F8, 0xD2D14B61},
		{0x35FA38C6, 0xBB04A2C1},
		{0xCB49E3C6, 0xC5626167},
	}
)

func edgeSecMSGEC(now time.Time) string {
	ticks := now.Unix() + edgeWinEpoch
	ticks -= ticks % 300
	ticks *= edgeTicksPerSecond
	raw := fmt.Sprintf("%d%s", ticks, edgeTrustedClientToken)
	cs64, sha := edgeTokenHash([]byte(raw))
	return cs64 + "-" + sha
}

func edgeTokenHash(data []byte) (string, string) {
	digest := edgeSHA256Digest(data)
	cs64Words := edgeCS64Digest(data, digest)
	var packed [8]byte
	binary.LittleEndian.PutUint32(packed[0:4], cs64Words[0])
	binary.LittleEndian.PutUint32(packed[4:8], cs64Words[1])
	return strings.ToUpper(hex.EncodeToString(packed[:])), strings.ToUpper(hex.EncodeToString(digest))
}

func edgeSHA256Digest(data []byte) []byte {
	if len(data) < 7 {
		panic("edge SHA256 token salt must be at least 7 bytes")
	}
	length := 57 + len(data)
	padded := make([]byte, 0, len(data)+64)
	padded = append(padded, data[7:]...)
	padded = append(padded, 0x80)
	zeros := ((55-length)%64 + 64) % 64
	padded = append(padded, make([]byte, zeros)...)
	var lenBytes [8]byte
	binary.BigEndian.PutUint64(lenBytes[:], uint64(length*8))
	padded = append(padded, lenBytes[:]...)

	state := edgeSHA256Init(data[:7])
	for offset := 0; offset < len(padded); offset += 64 {
		words := make([]uint32, 16, 64)
		for i := range words {
			words[i] = binary.BigEndian.Uint32(padded[offset+i*4:])
		}
		words = edgeExpandSHA256Schedule(words, 16)
		working := edgeSHA256Rounds(state, words, 0)
		for i := range state {
			state[i] += working[i]
		}
	}
	out := make([]byte, 32)
	for i, word := range state {
		binary.BigEndian.PutUint32(out[i*4:], word)
	}
	return out
}

func edgeSHA256Init(data []byte) [8]uint32 {
	words := make([]uint32, 31, 64)
	words[14] = uint32(data[0])<<16 | uint32(data[1])<<8 | uint32(data[2])
	words[15] = binary.BigEndian.Uint32(data[3:7])
	for index := 16; index < 30; index++ {
		value := edgeSHA256Schedule[index-16]
		if index-2 >= 14 {
			sigma := edgeSigma1(words[index-2])
			if index == 16 {
				sigma ^= edgeSHA256Sigma1Adjustment
			}
			value += sigma
		}
		if index-7 >= 14 {
			value += words[index-7]
		}
		if index-15 >= 14 {
			sigma := edgeSigma0(words[index-15])
			if index == 29 {
				sigma ^= edgeSHA256Sigma0Adjustment
			}
			value += sigma
		}
		words[index] = value
	}
	words[30] = edgeSigma1(words[28]) + words[23] + edgeSigma0(words[15]) + words[14] + edgeSHA256Adjustment - edgeSHA256RoundConstants[14]
	words = edgeExpandSHA256Schedule(words, 31)
	working := edgeSHA256Rounds(edgeSHA256State, words, 14)
	var out [8]uint32
	for i := range out {
		out[i] = edgeSHA256Initial[i] + working[i]
	}
	return out
}

func edgeExpandSHA256Schedule(words []uint32, firstWord int) []uint32 {
	for index := firstWord; index < 64; index++ {
		x, y := words[index-2], words[index-15]
		words = append(words, edgeSigma1(x)+words[index-7]+edgeSigma0(y)+words[index-16])
	}
	return words
}

func edgeSHA256Rounds(state [8]uint32, words []uint32, firstRound int) [8]uint32 {
	constants := edgeSHA256RoundConstants
	if firstRound == 14 {
		constants = edgeSHA256BlockConstants
	}
	a, b, c, d, e, f, g, h := state[0], state[1], state[2], state[3], state[4], state[5], state[6], state[7]
	for i := firstRound; i < 64; i++ {
		s1 := bits.RotateLeft32(e, -6) ^ bits.RotateLeft32(e, -11) ^ bits.RotateLeft32(e, -25)
		ch := g ^ (e & (f ^ g))
		t1 := h + s1 + ch + constants[i] + words[i]
		s0 := bits.RotateLeft32(a, -2) ^ bits.RotateLeft32(a, -13) ^ bits.RotateLeft32(a, -22)
		maj := (a & b) | (c & (a | b))
		t2 := s0 + maj
		h, g, f, e, d, c, b, a = g, f, e, d+t1, c, b, a, t1+t2
	}
	return [8]uint32{a, b, c, d, e, f, g, h}
}

func edgeSigma0(value uint32) uint32 {
	return bits.RotateLeft32(value, -7) ^ bits.RotateLeft32(value, -18) ^ (value >> 3)
}

func edgeSigma1(value uint32) uint32 {
	return bits.RotateLeft32(value, -17) ^ bits.RotateLeft32(value, -19) ^ (value >> 10)
}

func edgeRol16(value uint32) uint32 {
	return bits.RotateLeft32(value, 16)
}

func edgeWordsLE4Even(data []byte) []uint32 {
	padded := data
	if rem := len(padded) % 4; rem != 0 {
		padded = append(append([]byte(nil), padded...), make([]byte, 4-rem)...)
	}
	if len(padded) == 0 {
		return nil
	}
	words := make([]uint32, len(padded)/4)
	for i := range words {
		words[i] = binary.LittleEndian.Uint32(padded[i*4:])
	}
	if len(words)%2 != 0 {
		words = append(words, 0)
	}
	return words
}

func edgeCS64Digest(data, digest []byte) [2]uint32 {
	keyA := binary.LittleEndian.Uint32(digest[0:4]) | 1
	keyB := binary.LittleEndian.Uint32(digest[4:8]) | 1
	factors := [2]uint32{keyA * 0x82893933, keyB * 0x82893933}
	terms := make([]uint32, 0, len(edgeCS64Coefficients)+len(data)+2)
	offsets := make([]uint32, 0, len(edgeCS64Coefficients)+len(data)+2)
	for i, coeff := range edgeCS64Coefficients {
		terms = append(terms, coeff[0]*factors[i%2])
		offsets = append(offsets, coeff[1])
	}
	words := edgeWordsLE4Even(append([]byte{0}, data...))
	for index, word := range words {
		term := word * keyA
		offset := edgeRol16(word) * 0xEF0569FB
		if index%2 != 0 {
			term = word * keyB
			offset = edgeRol16(word) * 0xC31713DB
		}
		if index == 0 {
			term += 0xF2F90B1A * factors[0]
			offset += 0x0B1A0000
		}
		terms = append(terms, term)
		offsets = append(offsets, offset)
	}
	var swapAcc, swapLast, state, acc uint32
	for i := 0; i < len(terms); i += 2 {
		x, y := terms[i], terms[i+1]
		t := edgeRol16(offsets[i] + x)
		q := t * 0x76F50F34
		swapAcc += edgeRol16(q)*0xC3EFEA97 + q
		t = edgeRol16(offsets[i+1] + y)
		q = t * 0x1881CE3C
		swapLast = edgeRol16(q)*0x35BD1EC9 + q
		swapAcc += swapLast

		state = state*keyA + x
		state = edgeRol16(state) * 0xCF98B111
		state = edgeRol16(state) * 0x87085B9F
		state = edgeRol16(state) * 0x12CEB96D
		state = edgeRol16(state) * 0x257E1D83
		acc += state
		t = state*keyB + y
		t = edgeRol16(t) * 0xA27416F5
		t = edgeRol16(t) * 0xD38396FF
		state = edgeRol16(edgeRol16(t)*0x7C932B89) * 0xBFA49F69
		acc += state
	}
	return [2]uint32{swapLast ^ state, swapAcc ^ acc}
}
