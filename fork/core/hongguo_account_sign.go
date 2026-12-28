package core

// 红果账号读写专用签名（旧方言），照 GuoDuo（GPL-3.0）
// core/upstream/app-source.js 的 buildMedusa/helios/xGorgon/hashF13/
// branch2F13/md5SumV3/AesV3/keyHash/xmxor/deviceProto 与
// core/account-feed.cjs 的 signedPostRaw 请求头移植。
//
// 背景：1.0.44 账号读写用了取流的新方言签名器 hgCurSign（protobuf 新形态、
// 真实 ladon state），真机实测历史/收藏读能过，但预约读返回非 JSON、
// 收藏/进度写回被拒。GuoDuo 账号读写全程用这套旧方言，故账号层改用本文件，
// 取流与手机号登录路径保持原样不动。

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// 进程级 nonce 与启动时刻，照 GuoDuo 的 PROCESS_NONCE / PROCESS_STARTED：
// deviceProto 与 Medusa field16 用同一 nonce，整个进程不变。
var (
	hgOldProcessNonce   string
	hgOldProcessStarted int64
)

func init() {
	raw := make([]byte, 18)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	hgOldProcessNonce = base64.RawURLEncoding.EncodeToString(raw)
	hgOldProcessStarted = time.Now().UnixMilli()
}

// hgOldSignParams 一次签名用到的全部随机量，可注入以便与 GuoDuo JS 做 oracle 对齐。
type hgOldSignParams struct {
	MessageRand    uint32
	EnvLaunch      int64
	EnvPID         int64
	Random         uint32
	XMRand         uint32
	HeliosRandom   uint32
	GorgonNonce    uint16
	ReadingRequest int64
	NowSeconds     int64
	ProcessNonce   string
	ProcessStarted int64
}

func hgOldRandomParams() hgOldSignParams {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(err)
	}
	u32 := func(off int) uint32 { return binary.LittleEndian.Uint32(raw[off:]) }
	return hgOldSignParams{
		MessageRand:    u32(0),
		EnvLaunch:      100 + int64(u32(4)%21),
		EnvPID:         10001 + int64(u32(8)%2000),
		Random:         u32(12),
		XMRand:         u32(16),
		HeliosRandom:   u32(20),
		GorgonNonce:    uint16(raw[4]) | uint16(raw[5])<<8,
		ReadingRequest: int64(u32(8) & 0x7fffffff),
		NowSeconds:     time.Now().Unix(),
		ProcessNonce:   hgOldProcessNonce,
		ProcessStarted: hgOldProcessStarted,
	}
}

// hgOldEncodeQuery 照 GuoDuo pythonUrlEncode：encodeURIComponent 后把 !'() 再编码，
// * 与 ~ 保持原样（与新方言 hgCurEncodeQuery 的保留集不同）。
func hgOldEncodeQuery(pairs [][2]string) string {
	encode := func(s string) string {
		var sb strings.Builder
		for i := 0; i < len(s); i++ {
			c := s[i]
			if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
				strings.IndexByte("-_.~*", c) >= 0 {
				sb.WriteByte(c)
			} else {
				fmt.Fprintf(&sb, "%%%02X", c)
			}
		}
		return sb.String()
	}
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = encode(p[0]) + "=" + encode(p[1])
	}
	return strings.Join(parts, "&")
}

func hgOldBranchOf(query string, body []byte, khronos uint32) int {
	var bodyMd5 []byte
	if body != nil {
		sum := md5.Sum(body)
		bodyMd5 = sum[:]
	} else {
		bodyMd5 = make([]byte, 16)
	}
	iv := hgCurGetIV(0x20230928, hgCurSM3([]byte(query)))
	iv = hgCurGetIV(iv, bodyMd5)
	iv = hgCurGetIV(iv, hgCurLE32(khronos))
	low := int(iv & 15)
	return low - ((low*171)>>9)*3
}

// hgOldHashF13 照 GuoDuo hashF13：分支 0 走 SHA-256 形态的轮函数，
// 分支 2 复用已移植的 hgCurFactorBranch2（md5SumV3），分支 1 走兜底拼接。
func hgOldHashF13(querySm3, bodyMd5, tsBytes []byte, khronos uint32) []byte {
	iv := hgCurGetIV(0x20230928, querySm3)
	iv = hgCurGetIV(iv, bodyMd5)
	iv = hgCurGetIV(iv, tsBytes)
	low := int(iv & 15)
	ivV0 := (low * 171) >> 9
	branch := low - ivV0*3
	input := append(append(append([]byte{}, querySm3...), bodyMd5...), tsBytes...)
	if branch == 2 {
		return hgCurFactorBranch2(input, khronos, iv)
	}
	if branch != 0 {
		out := append(append([]byte{}, querySm3[:16]...), bodyMd5...)
		return append(out, hgCurLE32(hgCurSumMd5(append(append([]byte{}, querySm3...), bodyMd5...)))...)
	}
	ivV1 := [6]uint32{0xc4a78580, 0xb3c0fd39, 0xc58c5686, 0xc9aa3ba7, 0xf5a7adf2, 0x963c2ed1}[ivV0]
	countV1 := (ivV1 + khronos + 1) & 255
	countV2 := ivV1 + khronos
	tt02 := [64]uint32{
		0xebb64faf, 0x7aadcc2, 0xcf3187bf, 0xe01138ff, 0x6d0bfcff, 0x5a30a3be, 0xb41ad638, 0x34180eb8,
		0xf233eb6f, 0xb1a584cc, 0xccc30dc7, 0x47d1db51, 0xd55653de, 0x70a84fa1, 0x57473c12, 0xf76f0288,
		0x2c077f0a, 0xda0dcad0, 0xfbb86f6c, 0xfdc4cf00, 0x688a020d, 0xe676c6a6, 0x8cd6338b, 0x1a3c8d0e,
		0xcce8b06b, 0x6ad0ed0b, 0xa0522717, 0xdc71ac83, 0x2285db71, 0xd5b4dda6, 0x736f8650, 0x6560306c,
		0x617ce2a6, 0xe423417e, 0xa40e143, 0x544e4032, 0x88dffb2a, 0x716c1ae0, 0x4c467a88, 0x5b23bb3,
		0xe1d0b866, 0xbaa3dcb8, 0xae3374d3, 0xc3381a50, 0x1702f75b, 0xfe6da368, 0xf0b4cf48, 0x4e0ffbb8,
		0x72aad10d, 0x26c53a3d, 0xf2bce0f6, 0xb4557581, 0x4a257fdd, 0x8c3182a2, 0xab0b3b86, 0x3d5dfb14,
		0x4f103634, 0xd37b52d7, 0x444eff16, 0xeb0a33d1, 0x6ca86f6e, 0x284ba7, 0x8387cfa, 0x5fb37586,
	}
	var tt [64]uint32
	for i, v := range tt02 {
		tt[i] = hgCurRR(v, int(countV1))
	}
	n0 := (countV2 + 2) & 7
	data := append([]byte{}, input...)
	for _, value := range [4]uint32{0xfa, 0x45, 0x61, 0xd7} {
		data = append(data, byte(((value|(value<<8))>>n0)&255))
	}
	data = append(data, 0, 0, 0, 0, 0, 0, 0x01, 0xa0)
	di := make([]uint32, 0, 128)
	for i := 0; i+4 <= len(data); i += 4 {
		di = append(di, binary.BigEndian.Uint32(data[i:]))
	}
	rol := func(v uint32, n uint) uint32 { return v<<n | v>>(32-n) }
	di0 := di[0]
	for i := 0; i < 112; i++ {
		di1 := di[i+1]
		di14 := di[i+14]
		r1 := rol(di1, 14) ^ rol(di1, 25) ^ (di1 >> 3)
		r2 := rol(di14, 13) ^ rol(di14, 15) ^ (di14 >> 10)
		di = append(di, di0+di[i+9]+r1+r2)
		di0 = di1
	}
	init := [8]uint32{0x7aba4fc8, 0x67166507, 0x6403fa00, 0x340f512f, 984304912, 3005047866, 2874125293, 2152413264}
	for i := range init {
		init[i] = hgCurRR(init[i], int(countV2&31))
	}
	chosen := [6][11]int{
		{101, 5, 7, 6, 3, 2, 1, 0, 5, 4, 3},
		{96, 0, 6, 7, 5, 3, 2, 1, 5, 4, 4},
		{96, 7, 6, 2, 1, 4, 0, 5, 4, 3, 5},
		{99, 3, 6, 2, 4, 5, 1, 0, 0, 7, 6},
		{96, 0, 5, 6, 7, 3, 1, 2, 5, 4, 4},
		{100, 2, 0, 3, 5, 4, 6, 7, 2, 1, 5},
	}[ivV0]
	d := init
	for i := 0; i < chosen[0]; i++ {
		base := ivV1 + uint32(i)
		n0v := di[base&127]
		n1 := ((d[chosen[3]] ^ d[chosen[4]]) & d[chosen[1]]) ^ d[chosen[3]]
		n2 := rol(d[chosen[1]], 26) ^ rol(d[chosen[1]], 21) ^ rol(d[chosen[1]], 7)
		n4 := n0v + n1 + n2 + tt[base&63] + d[chosen[5]]
		n5 := rol(d[chosen[2]], 30) ^ rol(d[chosen[2]], 19) ^ rol(d[chosen[2]], 10)
		n6 := (d[chosen[2]] & d[chosen[6]]) | ((d[chosen[2]] | d[chosen[6]]) & d[chosen[7]])
		n7 := n5 + n6
		old := d[chosen[9]]
		// d.unshift(d.pop())：右旋一位
		last := d[7]
		copy(d[1:], d[:7])
		d[0] = last
		d[chosen[10]] = n7 + n4
		d[chosen[8]] = old + n4
	}
	ret := make([]byte, 32)
	for i := 0; i < 8; i++ {
		binary.BigEndian.PutUint32(ret[i*4:], d[i]+init[i])
	}
	for i := 0; i < 16; i++ {
		ret[i] ^= ret[i+16]
	}
	return append(ret[:16], hgCurLE32(hgCurSumMd5(ret[:16]))...)
}

func hgOldReverseBits(value byte) byte {
	var result byte
	for i := 0; i < 8; i++ {
		result = result<<1 | (value>>uint(i))&1
	}
	return result
}

// hgOldGorgon 照 GuoDuo xGorgon：sdk 字节 67503104、key 含 0x40、头 8404..4001，
// 与新方言 hgCurGorgon（sdk 0x04090900、flags）不同。
func hgOldGorgon(query string, body []byte, khronos uint32, nonce uint16) string {
	sdk := hgCurLE32(67503104)
	queryMd5 := md5.Sum([]byte(query))
	var bodyMd5 [4]byte
	if body != nil {
		sum := md5.Sum(body)
		copy(bodyMd5[:], sum[:4])
	}
	input := make([]byte, 0, 20)
	input = append(input, queryMd5[:4]...)
	input = append(input, bodyMd5[:]...)
	input = append(input, 0, 0, 0, 0)
	input = append(input, sdk...)
	input = append(input, hgCurBE32(khronos)...)
	key := [8]byte{0x4a, 0x40, 0x16, byte(nonce >> 8), 0x47, 0x6c, 0x01, byte(nonce)}
	s := make([]int, 256)
	for i := range s {
		s[i] = i
	}
	j := 0
	for i := 0; i < 256; i++ {
		j = (j + s[i] + int(key[i%len(key)])) & 255
		s[i] = s[j]
	}
	out := make([]byte, len(input))
	i, j := 0, 0
	for n, value := range input {
		i++
		x := s[i]
		j += x
		y := s[j&255]
		s[i] = y
		out[n] = value ^ byte(s[(y+y)&255])
	}
	for n := range out {
		value := (out[n] >> 4) | (out[n] << 4)
		next := out[0]
		if n+1 < len(out) {
			next = out[n+1]
		}
		out[n] = ^(hgOldReverseBits(next^value) ^ 20)
	}
	head := []byte{0x84, 0x04, byte(nonce), byte(nonce >> 8), 0x40, 0x01}
	return hex.EncodeToString(append(head, out...))
}

func hgOldPFloat(tag uint32, value float32) []byte {
	out := hgCurPKey(tag, 5)
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], math.Float32bits(value))
	return append(out, b[:]...)
}

func hgOldDeviceProto(deviceID string, params hgOldSignParams) []byte {
	var pb []byte
	pb = append(pb, hgCurPSInt(1, 1)...)
	pb = append(pb, hgCurPSInt(2, 2)...)
	pb = append(pb, hgCurPStr(3, "8662")...)
	pb = append(pb, hgCurPStr(4, deviceID)...)
	pb = append(pb, hgCurPStr(5, params.ProcessNonce)...)
	pb = append(pb, hgCurPStr(6, "!noperm!")...)
	pb = append(pb, hgCurPSInt(7, -888888)...)
	pb = append(pb, hgCurPSInt(8, -888888)...)
	pb = append(pb, hgCurPSInt(9, 3)...)
	pb = append(pb, hgCurPSInt(10, -888888)...)
	pb = append(pb, hgCurPStr(11, "!notset!")...)
	pb = append(pb, hgCurPStr(12, "Asia/Shanghai,8")...)
	pb = append(pb, hgCurPStr(13, "zh_CN")...)
	pb = append(pb, hgCurPSInt(14, 4)...)
	for tag := uint32(16); tag <= 21; tag++ {
		pb = append(pb, hgOldPFloat(tag, 0)...)
	}
	pb = append(pb, hgCurPStr(22, "16")...)
	pb = append(pb, hgCurPSInt(23, 41)...)
	pb = append(pb, hgCurPSInt(24, 36)...)
	for tag := uint32(25); tag <= 28; tag++ {
		pb = append(pb, hgCurPSInt(tag, params.ProcessStarted)...)
	}
	pb = append(pb, hgCurPSInt(29, -1)...)
	pb = append(pb, hgCurPStr(30, "25053RT47C")...)
	pb = append(pb, hgCurPStr(31, "Redmi")...)
	pb = append(pb, hgCurPStr(32, "25053RT47C")...)
	pb = append(pb, hgCurPStr(33, "25053RT47C")...)
	pb = append(pb, hgCurPStr(34, "Xiaomi")...)
	pb = append(pb, hgCurPStr(35, "Redmi")...)
	pb = append(pb, hgCurPStr(36, "Redmi")...)
	pb = append(pb, hgCurPSInt(38, 31)...)
	return pb
}

const hgOldSBoxB64 = "+n0Ia5xZs0sEXznQOEqRmQBnpiCf9U2Ccybu3xhmgzOAAxn72f6uqqmwUsYL83klTni0NqxdGieeiNu9PGPsSRXBMB/cuFbUbM3KCUPINaPvHvSW0vwOcnuUhNHqRVpiAj/TEoE0K91+5ijypUYTATsh9mE3KSoN7Yyvv51cuyR2D3XkU4nhmI2xmmVwT1RMWKtub4sjxAcRDLrPoKSO2AU9FLLadMPX577Wf95IFj6FkKFVt3dCIsmGUC4X+WQxLJvxbRxEaOPpqJOXyzJX6+Vxaq3AzMfF/WAdoi1Hp+JRaV56zgpBtpWP97mH4DoGEIq1+FvV8LyS/3wvwugbQOwb2r26mJEMsiuDQTRn+wrYdrVGBVlhI3WQhyrjUBVMrLF5667llUcEaPCGPVGLD8qO5LlO8hKCvA7V9+8oJc9bXelqVQLhM76T5/WtnT45JKji+hdX0HoNCDDWuKON/QeaxB5uImSX0h2wv0VmP2zd2yeApxHcpsVS+MC2yFwAc2B7oBkTqsk1SEvTpM2fmfMQREBUfin0Bh+iq6EvPPavhWI2IX9e3yAas7Tm/3KEj2UmlFp36kN4x0rMLBRrxuh0U/zUHM4xcAMYjJY4MonxOl/X+alpt2M3WMI7w3HLnpIBigtNiJu7T21v4P6lSd5WFgntnMEt7oF92XzRLkJbTcGmXepE/UVOG6E/0YnhfS+q26utWcuxzpooyeD2cDlK1/8w9d28VzsRjbLuALbmGlp8+d7EzS6Au7lMpZ+ECMZvQmzwJ+eLOpxR+2chdUExp8ogQyq3v9l68rX4jCwjg0+PYKAEEzcU4wHFY2ZcdIHfWL1okD3SszT0GZMyKdZJrg1L2AeerB4tC0C4crp2EHGo5FYdSP7lwkeR2ocmnR+Ia8CYviUJlzOjhRZef9xuVOn3qcjow3fQgivsAmKKkg4+sA8F8/GWeDiGNhg8JM8KtFPMYWWkx5TVFX5t73kiNRJqjlIGVXtGZFCV4gzt0xcDopuZ6xz8r9Rzafpf9ywev8jh8592gHFIqpStZPuJxmDDMrNN0uBE3V+oscdoIzTJbRJ/t+sVvqnReJOgDJKk10fjisJwqyZBmnmn2BSFj8BvVtCMEbkuPOKdzw7eA11GPs04Qw8zWtkaZWwiO/wwpojqN6K0jY5RnNZA7vn4hPSul+nKCkVnVwQvg1zVxcSCtqORmB9KrJaBbssbCQivGJVJfVTt+hYxOtq4ZvWl8f4QAQZ0zGPffCgl9s6yT4vlvIdpu4YhBwA25wtQWZsc6GJYGWHyvSdeuh3mmUI9DSq13Fsp8C1MU3tqc04/df9LoTUXVXI5INOw/e8C7Hd+5CvbkMEFnnrUUmskEw=="

var hgOldSBox []byte

func init() {
	box, err := base64.StdEncoding.DecodeString(hgOldSBoxB64)
	if err != nil || len(box) != 1024 {
		panic("hongguo account sign sbox invalid")
	}
	hgOldSBox = box
}

type hgOldAesV3 struct {
	box   []byte
	con   [4]int
	con2  [4]int
	order [16]int
	keys  [12][4]byte
}

func hgOldNewAesV3(key []byte, khronos uint32) *hgOldAesV3 {
	wordSize := int(khronos & 3)
	aes := &hgOldAesV3{
		box:  hgOldSBox[wordSize*256 : (wordSize+1)*256],
		con:  [4][4]int{{1, 0, 2, 3}, {1, 3, 0, 2}, {0, 1, 3, 2}, {1, 0, 2, 3}}[wordSize],
		con2: [4][4]int{{1, 0, 2, 3}, {2, 0, 3, 1}, {0, 1, 3, 2}, {1, 0, 2, 3}}[wordSize],
		order: [4][16]int{
			{0, 9, 14, 11, 4, 13, 2, 7, 8, 1, 6, 15, 12, 5, 10, 3},
			{0, 9, 14, 15, 4, 13, 2, 7, 8, 1, 6, 3, 12, 5, 10, 11},
			{0, 9, 14, 7, 4, 13, 2, 11, 8, 1, 6, 3, 12, 5, 10, 15},
			{0, 9, 14, 11, 4, 13, 2, 7, 8, 1, 6, 15, 12, 5, 10, 3},
		}[wordSize],
	}
	ini := [4]uint32{0xca025ddc, 0x823dc546, 0xc9420583, 0xc298225f}[wordSize]
	var expanded [48]byte
	for i := 0; i < 16; i++ {
		expanded[i] = hgCurLE32(ini)[i%4] ^ key[i%len(key)]
	}
	rounds := 8
	for i := 4; i < 12; i++ {
		at := 4 * (i - 1)
		a, b, c, d := expanded[at], expanded[at+1], expanded[at+2], expanded[at+3]
		if i&3 == 0 {
			t := byte((ini >> uint(rounds&24)) ^ uint32(aes.box[b]))
			b = aes.box[c]
			c = aes.box[d]
			d = aes.box[a]
			a = t
		}
		rounds += 2
		expanded[at+4] = a ^ expanded[at-12]
		expanded[at+5] = b ^ expanded[at-11]
		expanded[at+6] = c ^ expanded[at-10]
		expanded[at+7] = d ^ expanded[at-9]
	}
	for i := 0; i < 12; i++ {
		copy(aes.keys[i][:], expanded[i*4:i*4+4])
	}
	return aes
}

func (aes *hgOldAesV3) add(rows *[4][4]byte, keys [][4]byte) {
	for i := 0; i < 4; i++ {
		for j := 0; j < 4; j++ {
			rows[i][j] ^= keys[i][j]
		}
	}
}

func (aes *hgOldAesV3) addCon(rows *[4][4]byte, keys [][4]byte) {
	for i := 0; i < 4; i++ {
		for j := 0; j < 4; j++ {
			rows[i][j] ^= keys[i][aes.con2[j]]
		}
	}
}

func (aes *hgOldAesV3) sub(rows *[4][4]byte) {
	for i := 0; i < 4; i++ {
		for j := 0; j < 4; j++ {
			rows[i][j] = aes.box[rows[i][j]]
		}
	}
	old := *rows
	for i := 0; i < 4; i++ {
		rows[i] = old[aes.con2[i]]
	}
}

func (aes *hgOldAesV3) shift(rows *[4][4]byte) {
	var flat [16]byte
	for i := 0; i < 4; i++ {
		copy(flat[i*4:], rows[i][:])
	}
	for i := 0; i < 16; i++ {
		rows[i/4][i%4] = flat[aes.order[i]]
	}
}

func (aes *hgOldAesV3) shiftCon(rows *[4][4]byte) {
	old := *rows
	for i := 0; i < 4; i++ {
		for j := 0; j < 4; j++ {
			rows[i][j] = old[i][aes.con2[j]]
		}
	}
}

func hgOldAesMix(rows *[4][4]byte) {
	xt := func(x byte) byte {
		if x&128 != 0 {
			return (x << 1) ^ 0x1b
		}
		return x << 1
	}
	for i := 0; i < 4; i++ {
		t := rows[0][i] ^ rows[1][i] ^ rows[2][i] ^ rows[3][i]
		u := rows[0][i]
		rows[0][i] ^= t ^ xt(rows[0][i]^rows[1][i])
		rows[1][i] ^= t ^ xt(rows[1][i]^rows[2][i])
		rows[2][i] ^= t ^ xt(rows[2][i]^rows[3][i])
		rows[3][i] ^= t ^ xt(rows[3][i]^u)
	}
}

func (aes *hgOldAesV3) block(value []byte) []byte {
	var rows [4][4]byte
	for i := 0; i < 4; i++ {
		copy(rows[i][:], value[i*4:i*4+4])
	}
	aes.addCon(&rows, aes.keys[0:4])
	for i := 1; i < 3; i++ {
		aes.sub(&rows)
		aes.shift(&rows)
		if i == 1 {
			aes.shiftCon(&rows)
			hgOldAesMix(&rows)
		}
		aes.addCon(&rows, aes.keys[i*4:])
	}
	aes.add(&rows, aes.keys[4:])
	out := make([]byte, 0, 16)
	for i := 0; i < 4; i++ {
		out = append(out, rows[i][:]...)
	}
	return out
}

func (aes *hgOldAesV3) encrypt(data, iv []byte) []byte {
	plaintext := make([]byte, 32)
	for i := 0; i < 31; i++ {
		at := i * 8
		n := (data[at] >> 4) & 2
		n |= data[at+1] & 64
		n |= (data[at+2] >> 2) & 1
		n |= (data[at+3] << 3) & 128
		n |= (data[at+4] >> 1) & 4
		n |= (data[at+5] << 3) & 16
		n |= (data[at+6] << 5) & 32
		plaintext[i] = n | (data[at+7]>>4)&8
	}
	plaintext[31] = 1
	var key []byte
	previous := append([]byte{}, iv...)
	for at := 0; at < len(plaintext); at += 16 {
		chunk := make([]byte, 16)
		for i := range chunk {
			chunk[i] = plaintext[at+i] ^ previous[i]
		}
		value := aes.block(chunk)
		key = append(key, value...)
		previous = value
	}
	out := append([]byte{}, data...)
	for i := 0; i < 31; i++ {
		at := i * 8
		k := key[i]
		out[at] = out[at]&0xdf | (k<<4)&32
		out[at+1] = out[at+1]&0xbf | k&64
		out[at+2] = out[at+2]&0xfb | (k<<2)&4
		out[at+3] = out[at+3]&0xef | (k>>3)&16
		out[at+4] = out[at+4]&0xf7 | (k+k)&8
		out[at+5] = out[at+5]&0xfd | (k>>3)&2
		out[at+6] = out[at+6]&0xfe | (k>>5)&1
		out[at+7] = out[at+7]&0x7f | (k<<4)&128
	}
	return append([]byte{key[len(key)-1]}, out...)
}

func hgOldXmxor(data, key []byte) []byte {
	encoded := make([]byte, len(data))
	for i := 0; i < len(data); i++ {
		at := (i * 4) & 28
		d0 := int(key[at])
		d1 := int(key[at+1])
		d2 := int(((data[i]<<4)|(data[i]>>4))&255) + d0
		d2 = (^d2) ^ d1
		d2 = int(((byte(d2) << 3) | (byte(d2) >> 5)) & 255)
		d2 = (d2 + d1) & 255
		d2 = (d2 ^ d0) & 255
		encoded[len(data)-i-1] = byte(^d2)
	}
	last := encoded[len(encoded)-1] ^ encoded[len(encoded)-2]
	first := encoded[0]
	encoded[0] = byte(int(^last) + int(first))
	encoded[1] = byte(int(encoded[0]^encoded[len(encoded)-1]^254) + int(encoded[1]))
	encoded[2] = byte(int(encoded[2]) + int(byte(last-first)^byte((encoded[1]<<3)|(encoded[1]>>5))^2))
	for i := 0; i < len(encoded)-4; i++ {
		temp := byte((encoded[i+2]<<3)|(encoded[i+2]>>5)) ^ encoded[i+1] ^ byte(i+3)
		encoded[i+3] = byte(int(^temp) + int(encoded[i+3]))
	}
	encoded[len(encoded)-1] ^= encoded[len(encoded)-2]
	sum := 0
	for i := 0; i < len(encoded)-1; i++ {
		sum += int(encoded[i+1])
	}
	encoded[0] = byte(int(encoded[0]^encoded[1]) + sum)
	return encoded
}

func hgOldKeyHash(signKey []byte, random uint32) (hash, seed []byte) {
	input := append(append(append([]byte{}, signKey...), hgCurLE32(random)...), signKey...)
	hash = hgCurSM3(input)
	d1 := (random >> 16) & 255
	d2 := ((d1 << 11) | (random >> 24)) ^ (d1 >> 5) ^ d1
	return hash, hgCurLE32(^d2)
}

// hgOldBuildMedusa 照 GuoDuo buildMedusa：protobuf field8 v04.06.04-ml-android、
// field19 queryHash、field21=312、env v04.06.04.03-bugfix + deviceProto。
func hgOldBuildMedusa(url string, body []byte, khronos uint32, deviceID, versionName string, params hgOldSignParams) string {
	var bodyMd5 []byte
	if body != nil {
		sum := md5.Sum(body)
		bodyMd5 = sum[:]
	} else {
		bodyMd5 = make([]byte, 16)
	}
	query := url[strings.Index(url, "?")+1:]
	querySm3 := hgCurSM3([]byte(query))
	queryBodyTs := hgOldHashF13(querySm3, bodyMd5, hgCurLE32(khronos), khronos)
	var nested []byte
	nested = append(nested, hgCurPSInt(1, 111)...)
	nested = append(nested, hgCurPSInt(2, 10)...)
	nested = append(nested, hgCurPSInt(3, 694367)...)
	nested = append(nested, hgCurPSInt(5, 586952199)...)
	var env []byte
	env = append(env, hgCurPSInt(1, params.EnvLaunch)...)
	env = append(env, hgCurPSInt(2, 146331399)...)
	env = append(env, hgCurPSInt(3, 146331396)...)
	env = append(env, hgCurPSInt(5, 7)...)
	env = append(env, hgCurPStr(6, "v04.06.04.03-bugfix")...)
	env = append(env, hgCurPSInt(7, params.EnvPID)...)
	env = append(env, hgCurPBytes(12, hgOldDeviceProto(deviceID, params))...)
	var envTime []byte
	envTime = append(envTime, hgCurPSInt(1, params.NowSeconds)...)
	envTime = append(envTime, hgCurPSInt(2, -2)...)
	envTime = append(envTime, hgCurPSInt(4, 200)...)
	env = append(env, hgCurPBytes(13, envTime)...)
	env = append(env, hgCurPStr(14, versionName)...)
	queryHash := hgCurSM3(append(append(append([]byte{}, query...), bodyMd5...), []byte("none")...))
	header16, _ := hex.DecodeString("f7e85ffad7d7dc3bd62ac87057cf6118")
	field10, _ := hex.DecodeString("4001000000000000")
	var message []byte
	message = append(message, hgCurPBytes(1, header16)...)
	message = append(message, hgCurPSInt(2, 3)...)
	message = append(message, hgCurPSInt(3, int64(params.MessageRand))...)
	message = append(message, hgCurPStr(4, "8662")...)
	message = append(message, hgCurPStr(5, deviceID)...)
	message = append(message, hgCurPStr(6, "1588093228")...)
	message = append(message, hgCurPStr(7, versionName)...)
	message = append(message, hgCurPStr(8, "v04.06.04-ml-android")...)
	message = append(message, hgCurPSInt(9, 67503104)...)
	message = append(message, hgCurPBytes(10, field10)...)
	message = append(message, hgCurPSInt(12, int64(khronos))...)
	message = append(message, hgCurPBytes(13, queryBodyTs)...)
	message = append(message, hgCurPBytes(14, querySm3[:6])...)
	message = append(message, hgCurPBytes(15, nested)...)
	message = append(message, hgCurPStr(16, params.ProcessNonce)...)
	message = append(message, hgCurPSInt(17, int64(khronos))...)
	message = append(message, hgCurPBytes(19, queryHash)...)
	message = append(message, hgCurPStr(20, "none")...)
	message = append(message, hgCurPSInt(21, 312)...)
	message = append(message, hgCurPBytes(23, env)...)
	message = append(message, hgCurPStr(24, `{"cmr":16777216,"cmr2":16777216,"un_h":1879194040,"vpn":0,"kd":0,"fkd":3672518972,"pd":-1872573247,"dyn":"","do":0,"tk":true}`)...)
	signKey, _ := hex.DecodeString("8ebdfa3806ecc5cee79423e6029ed82540bc2218bb7eaef71cb691f7aa8aa2f5")
	hash, seed := hgOldKeyHash(signKey, params.Random)
	transformed := hgOldXmxor(message, hash)
	transformed = append(append([]byte{}, field10...), transformed...)
	for i, j := 0, len(transformed)-1; i < j; i, j = i+1, j-1 {
		transformed[i], transformed[j] = transformed[j], transformed[i]
	}
	for i := range transformed {
		transformed[i] ^= seed[(^i)&3]
	}
	check := uint32(querySm3[0]&63)<<14 | 0x18000001 | uint32(queryBodyTs[0]&63)<<8
	packed := []byte{0x35}
	packed = append(packed, hgCurLE32(params.XMRand)...)
	packed = append(packed, hgCurLE32(check)...)
	packed = append(packed, transformed...)
	packed = append(packed, byte(params.Random>>16), byte(params.Random>>24))
	aesKey, _ := hex.DecodeString("f1593376766ea98d34f31b057a9d5be4")
	aesIV, _ := hex.DecodeString("1fe109a4125283f418de9e051a969e12")
	encrypted := hgOldNewAesV3(aesKey, khronos).encrypt(packed, aesIV)
	version, _ := hex.DecodeString("03000000f7e85ffad7d7dc3bd62ac87057cf6118")
	prefix := make([]byte, 20)
	for i := 0; i < 20; i += 4 {
		binary.LittleEndian.PutUint32(prefix[i:], binary.LittleEndian.Uint32(version[i:])^khronos)
	}
	out := append(prefix, byte(params.Random), byte(params.Random>>8), 0, 1)
	out = append(out, encrypted...)
	return base64.StdEncoding.EncodeToString(out)
}

var errHGOldSign = errors.New("hongguo account signer: selector search failed")

// hgOldSignAccountRead 照 GuoDuo signedAccountRequest：分支 0、假 ladon/argus。
func hgOldSignAccountRead(pairs [][2]string, base, apiPath string, device *hgAccountDevice, nowMillis int64, params hgOldSignParams) (string, map[string]string, error) {
	khronos := uint32(nowMillis / 1000)
	for n := int64(0); n < 128; n++ {
		ticket := nowMillis + n
		q := append(append([][2]string{}, pairs...),
			[2]string{"ts", fmt.Sprintf("%d", khronos)},
			[2]string{"_rticket", fmt.Sprintf("%d", ticket)})
		query := hgOldEncodeQuery(q)
		url := base + apiPath + "?" + query
		if hgOldBranchOf(query, nil, khronos) != 0 {
			continue
		}
		headers := map[string]string{
			"User-Agent":           hgAccountReadUA,
			"Accept":               "application/json; charset=utf-8,application/x-protobuf",
			"x-ss-req-ticket":      fmt.Sprintf("%d", ticket),
			"x-tt-request-tag":     "t=0;n=0",
			"sdk-version":          "2",
			"passport-sdk-version": "50561",
			"x-xs-from-web":        "0",
			"x-khronos":            fmt.Sprintf("%d", khronos),
			"x-ladon":              base64.StdEncoding.EncodeToString(hgCurBE32(khronos)),
			"x-argus":              base64.StdEncoding.EncodeToString(hgCurLE32(khronos)),
			"x-gorgon":             hgOldGorgon(query, nil, khronos, params.GorgonNonce),
			"x-helios":             hgCurHelios(uint64(khronos), "1588093228", "8662", params.HeliosRandom),
			"x-medusa":             hgOldBuildMedusa(url, nil, khronos, device.DeviceID, "7.2.2.32", params),
			"x-tt-dt":              "",
		}
		return query, headers, nil
	}
	return "", nil, errHGOldSign
}

// hgOldSignAccountWrite 照 GuoDuo account-feed.cjs signedPostRaw：分支 2、
// 无 Argus/Ladon、X-SS-STUB 大写 MD5。
func hgOldSignAccountWrite(pairs [][2]string, base, apiPath string, body []byte, device *hgAccountDevice, nowMillis int64, params hgOldSignParams) (string, map[string]string, error) {
	khronos := uint32(nowMillis / 1000)
	for n := int64(0); n < 128; n++ {
		ticket := nowMillis + n
		q := append(append([][2]string{}, pairs...),
			[2]string{"ts", fmt.Sprintf("%d", khronos)},
			[2]string{"_rticket", fmt.Sprintf("%d", ticket)})
		query := hgOldEncodeQuery(q)
		url := base + apiPath + "?" + query
		if hgOldBranchOf(query, body, khronos) != 2 {
			continue
		}
		stub := md5.Sum(body)
		headers := map[string]string{
			"User-Agent":            hgAccountWriteUA,
			"Passport-Sdk-Version":  "50561",
			"X-Reading-Request":     fmt.Sprintf("%d-%d", nowMillis, params.ReadingRequest),
			"Accept":                "application/json",
			"X-XS-From-Web":         "0",
			"Sdk-Version":           "2",
			"X-SS-DP":               "8662",
			"X-Tt-Store-Region":     "cn",
			"X-Tt-Store-Region-Src": "did",
			"Content-Type":          "application/json; charset=utf-8",
			"X-Khronos":             fmt.Sprintf("%d", khronos),
			"X-SS-Req-Ticket":       fmt.Sprintf("%d", ticket),
			"X-Helios":              hgCurHelios(uint64(khronos), "1588093228", "8662", params.HeliosRandom),
			"X-Medusa":              hgOldBuildMedusa(url, body, khronos, device.DeviceID, "7.3.5.32", params),
			"X-Gorgon":              hgOldGorgon(query, body, khronos, params.GorgonNonce),
			"X-SS-STUB":             strings.ToUpper(hex.EncodeToString(stub[:])),
		}
		return query, headers, nil
	}
	return "", nil, errHGOldSign
}
