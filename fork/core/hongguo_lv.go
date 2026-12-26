package core

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const hongguoLVLicenseID = 1611921764
const hongguoLVTabBase = "https://api5-normal-sinfonlinea.fqnovel.com/reading/bookapi/video_tab/video_model/v1/"
const hongguoLVSingleBase = "https://api5-normal-sinfonlinea.fqnovel.com/novel/player/video_model/v1/"
const hongguoLVRegisterUA = "com.phoenix.read/73932 (Linux; U; Android 14; zh_CN; 23127PN0CC; Build/UKQ1.230804.001; Cronet/TTNetVersion:8d40f833 2026-03-03 QuicVersion:21ac1950 2025-11-18)"
const hongguoLVTabUA = "com.phoenix.read/73932 (Linux; U; Android 16; zh_CN; 25053RT47C; Build/BP2A.250605.031.A3; Cronet/TTNetVersion:04657795 2026-01-23 QuicVersion:c67e9834 2025-09-08)"
const hongguoLVPlayUA = "com.phoenix.read/73932 (Linux; U; Android 12; zh_CN_#Hans; PGT-AN10; Build/V417IR;tt-ok/3.12.13.20)"
const hongguoLVIdentityTTL = 2 * time.Hour

var hongguoLVRegisterHosts = []string{
	"https://log5-applog-lf.fqnovel.com",
	"https://log5-applog.fqnovel.com",
	"https://log0-applog-lf.fqnovel.com",
}

var hongguoLVArgusSignKey = []byte{0xfc, 0x78, 0xe0, 0xa9, 0x65, 0x7a, 0x0c, 0x74, 0x8c, 0xe5, 0x15, 0x59, 0x90, 0x3c, 0xcf, 0x03, 0x51, 0x0e, 0x51, 0xd3, 0xcf, 0xf2, 0x32, 0xd7, 0x13, 0x43, 0xe8, 0x8a, 0x32, 0x1c, 0x53, 0x04}
var hongguoLVArgusAESKey = []byte{0xd3, 0x1e, 0x37, 0x18, 0x28, 0x8a, 0x10, 0x27, 0xba, 0xab, 0x59, 0xf1, 0x46, 0xa0, 0x9a, 0x9c}
var hongguoLVArgusAESIV = []byte{0xea, 0x18, 0x0a, 0x03, 0x36, 0xed, 0x35, 0x2f, 0xcd, 0x24, 0xe4, 0xd5, 0x00, 0x18, 0xae, 0x54}
var hongguoLVArgusMagic = []byte{0xf2, 0xf7, 0xfc, 0xff, 0xf2, 0xf7, 0xfc, 0xff}
var hongguoLVArgusTail = []byte{0xea, 0xfb, 0x2c, 0xfe, 0x85, 0x68, 0x51, 0x91, 0x54}

func hongguoLVVarint(value uint32) []byte {
	var out []byte
	for value >= 128 {
		out = append(out, byte(value&127)|128)
		value >>= 7
	}
	return append(out, byte(value))
}

func hongguoLVPBVarint(tag, value uint32) []byte {
	out := hongguoLVVarint(tag << 3)
	return append(out, hongguoLVVarint(value)...)
}

func hongguoLVPBBytes(tag uint32, value []byte) []byte {
	out := hongguoLVVarint(tag<<3 | 2)
	out = append(out, hongguoLVVarint(uint32(len(value)))...)
	return append(out, value...)
}

func hongguoLVPBStr(tag uint32, value string) []byte {
	return hongguoLVPBBytes(tag, []byte(value))
}

func hongguoLVSimonKeys(key [4]uint64) [72]uint64 {
	var expanded [72]uint64
	copy(expanded[:], key[:])
	for i := 4; i < 72; i++ {
		tmp := bits.RotateLeft64(expanded[i-1], -3) ^ expanded[i-3]
		tmp ^= bits.RotateLeft64(tmp, -1)
		bit := (uint64(0x3dc94c3a046d678b) >> uint((i-4)%62)) & 1
		expanded[i] = ^expanded[i-4] ^ tmp ^ bit ^ 3
	}
	return expanded
}

func hongguoLVSimonEncrypt(left, right uint64, keys [72]uint64) (uint64, uint64) {
	x, y := left, right
	for _, roundKey := range keys {
		previous := y
		y = x ^ (bits.RotateLeft64(y, 1) & bits.RotateLeft64(y, 8)) ^ bits.RotateLeft64(y, 2) ^ roundKey
		x = previous
	}
	return x, y
}

func hongguoLVPad16(data []byte) []byte {
	pad := 16 - len(data)%16
	out := append([]byte(nil), data...)
	for i := 0; i < pad; i++ {
		out = append(out, byte(pad))
	}
	return out
}

func hongguoLVQueryParam(query, name string) string {
	for _, part := range strings.Split(query, "&") {
		key, value, _ := strings.Cut(part, "=")
		if key == name {
			return value
		}
	}
	return ""
}

func hongguoLVArgus(query, stubHex string, ts int64, aid int64, deviceID, installID string, randField uint32) string {
	if aid == 0 {
		aid = 1967
	}
	var bodyHash []byte
	if stubHex == "" {
		sum := hongguoSM3(make([]byte, 16))
		bodyHash = sum[:6]
	} else {
		raw, err := hex.DecodeString(stubHex)
		if err != nil {
			raw = nil
		}
		sum := hongguoSM3(raw)
		bodyHash = sum[:6]
	}
	var queryHash []byte
	if query == "" {
		sum := hongguoSM3(make([]byte, 16))
		queryHash = sum[:6]
	} else {
		sum := hongguoSM3([]byte(query))
		queryHash = sum[:6]
	}
	var counters []byte
	counters = append(counters, hongguoLVPBVarint(1, 1)...)
	counters = append(counters, hongguoLVPBVarint(2, 1)...)
	counters = append(counters, hongguoLVPBVarint(3, 1)...)
	counters = append(counters, hongguoLVPBVarint(7, 0xc792eccc)...)
	var env []byte
	env = append(env, hongguoLVPBStr(1, "NX551J")...)
	env = append(env, hongguoLVPBVarint(2, 8196)...)
	env = append(env, hongguoLVPBVarint(4, 0x80e0d800)...)
	var bean []byte
	bean = append(bean, hongguoLVPBVarint(1, 1077940818)...)
	bean = append(bean, hongguoLVPBVarint(2, 2)...)
	bean = append(bean, hongguoLVPBVarint(3, randField)...)
	bean = append(bean, hongguoLVPBStr(4, strconv.FormatInt(aid, 10))...)
	bean = append(bean, hongguoLVPBStr(5, deviceID)...)
	bean = append(bean, hongguoLVPBStr(6, strconv.Itoa(hongguoLVLicenseID))...)
	bean = append(bean, hongguoLVPBStr(7, hongguoLVQueryParam(query, "version_name"))...)
	bean = append(bean, hongguoLVPBStr(8, "v04.04.05-ov-android")...)
	bean = append(bean, hongguoLVPBVarint(9, 134744640)...)
	bean = append(bean, hongguoLVPBBytes(10, make([]byte, 8))...)
	bean = append(bean, hongguoLVPBVarint(11, 0)...)
	bean = append(bean, hongguoLVPBVarint(12, uint32(ts<<1))...)
	bean = append(bean, hongguoLVPBBytes(13, bodyHash)...)
	bean = append(bean, hongguoLVPBBytes(14, queryHash)...)
	bean = append(bean, hongguoLVPBBytes(15, counters)...)
	bean = append(bean, hongguoLVPBStr(16, installID)...)
	bean = append(bean, hongguoLVPBStr(20, "none")...)
	bean = append(bean, hongguoLVPBVarint(21, 738)...)
	bean = append(bean, hongguoLVPBBytes(23, env)...)
	bean = append(bean, hongguoLVPBVarint(25, 2)...)
	protobuf := hongguoLVPad16(bean)
	var key [4]uint64
	for i := 0; i < 4; i++ {
		key[i] = binary.LittleEndian.Uint64(hongguoLVArgusSignKey[i*8:])
	}
	keys := hongguoLVSimonKeys(key)
	framed := append([]byte(nil), hongguoLVArgusMagic...)
	for at := 0; at < len(protobuf); at += 16 {
		left, right := hongguoLVSimonEncrypt(
			binary.LittleEndian.Uint64(protobuf[at:]),
			binary.LittleEndian.Uint64(protobuf[at+8:]), keys)
		var block [16]byte
		binary.LittleEndian.PutUint64(block[0:], left)
		binary.LittleEndian.PutUint64(block[8:], right)
		framed = append(framed, block[:]...)
	}
	framed = append(framed, hongguoLVArgusTail...)
	for i := 8; i < len(framed); i++ {
		framed[i] ^= hongguoLVArgusMagic[i%8]
	}
	for i, j := 0, len(framed)-1; i < j; i, j = i+1, j-1 {
		framed[i], framed[j] = framed[j], framed[i]
	}
	padded := hongguoLVPad16(append(framed, 'a', 'o'))
	block, err := aes.NewCipher(hongguoLVArgusAESKey)
	if err != nil {
		return ""
	}
	ciphertext := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, hongguoLVArgusAESIV).CryptBlocks(ciphertext, padded)
	return base64.StdEncoding.EncodeToString(append([]byte{0xf2, 0x81}, ciphertext...))
}

func hongguoLVLadon(ts int64, aid int64, random4 []byte) string {
	aidText := strconv.FormatInt(aid, 10)
	digest := md5.Sum(append(append([]byte(nil), random4...), aidText...))
	ascii := []byte(hex.EncodeToString(digest[:]))
	var words [4]uint64
	for i := 0; i < 4; i++ {
		words[i] = binary.LittleEndian.Uint64(ascii[i*8:])
	}
	table := []uint64{words[0]}
	queue := []uint64{words[2], words[3]}
	b0, b8 := words[0], words[1]
	for i := 0; i < 34; i++ {
		x8 := (bits.RotateLeft64(b8, -8) + b0) ^ uint64(i)
		queue = append(queue, x8)
		x8 ^= bits.RotateLeft64(b0, 3)
		table = append(table, x8)
		b0 = x8
		b8 = queue[0]
		queue = queue[1:]
	}
	input := hongguoLVPad16([]byte(fmt.Sprintf("%d-%d-%s", ts, hongguoLVLicenseID, aidText)))
	out := make([]byte, len(input))
	for at := 0; at < len(input); at += 16 {
		a := binary.LittleEndian.Uint64(input[at:])
		b := binary.LittleEndian.Uint64(input[at+8:])
		for i := 0; i < 34; i++ {
			b = table[i] ^ (a + bits.RotateLeft64(b, -8))
			a = b ^ bits.RotateLeft64(a, 3)
		}
		binary.LittleEndian.PutUint64(out[at:], a)
		binary.LittleEndian.PutUint64(out[at+8:], b)
	}
	return base64.StdEncoding.EncodeToString(append(append([]byte(nil), random4...), out...))
}

func hongguoLVGorgon(query string, body []byte, ts int64, nonce uint16) string {
	queryDigest := md5.Sum([]byte(query))
	input := make([]byte, 0, 20)
	input = append(input, queryDigest[:4]...)
	if len(body) > 0 {
		bodyDigest := md5.Sum(body)
		input = append(input, bodyDigest[:4]...)
	} else {
		input = append(input, 0, 0, 0, 0)
	}
	var sdk [4]byte
	binary.LittleEndian.PutUint32(sdk[:], 67503104)
	input = append(input, 0, 0, 0, 0)
	input = append(input, sdk[:]...)
	var tsBuf [4]byte
	binary.BigEndian.PutUint32(tsBuf[:], uint32(ts))
	input = append(input, tsBuf[:]...)
	key := []byte{0x4a, 0x40, 0x16, byte(nonce >> 8), 0x47, 0x6c, 0x01, byte(nonce)}
	table := make([]byte, 256)
	for i := range table {
		table[i] = byte(i)
	}
	j := 0
	for i := 0; i < 256; i++ {
		j = (j + int(table[i]) + int(key[i%len(key)])) & 255
		table[i] = table[j]
	}
	out := make([]byte, len(input))
	i, jj := 0, 0
	for n, value := range input {
		i++
		x := table[i]
		jj += int(x)
		y := table[jj&255]
		table[i] = y
		out[n] = value ^ table[(int(y)+int(y))&255]
	}
	for n := range out {
		value := (out[n] >> 4) | (out[n] << 4)
		next := out[0]
		if n+1 < len(out) {
			next = out[n+1]
		}
		vv := next ^ value
		var rev byte
		for b := 0; b < 8; b++ {
			rev |= ((vv >> uint(b)) & 1) << uint(7-b)
		}
		out[n] = ^(rev ^ 20)
	}
	head := []byte{0x84, 0x04, byte(nonce), byte(nonce >> 8), 0x40, 0x01}
	return hex.EncodeToString(append(head, out...))
}

func hongguoLVTTEncrypt(plain, seed []byte) ([]byte, error) {
	var buffer bytes.Buffer
	writer, err := gzip.NewWriterLevel(&buffer, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := writer.Write(plain); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	compressed := buffer.Bytes()
	copy(compressed, []byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 0})
	salt, err := hex.DecodeString(hongguoPlayURLSalt)
	if err != nil {
		return nil, err
	}
	inner := sha512.Sum512(seed)
	derived := sha512.Sum512(append(append([]byte(nil), inner[:]...), salt...))
	digest := sha512.Sum512(compressed)
	plaintext := append(append([]byte(nil), digest[:]...), compressed...)
	pad := aes.BlockSize - len(plaintext)%aes.BlockSize
	for i := 0; i < pad; i++ {
		plaintext = append(plaintext, byte(pad))
	}
	block, err := aes.NewCipher(derived[:16])
	if err != nil {
		return nil, err
	}
	ciphertext := make([]byte, len(plaintext))
	cipher.NewCBCEncrypter(block, derived[16:32]).CryptBlocks(ciphertext, plaintext)
	out := []byte{0x74, 0x63, 5, 0x10, 0, 0}
	out = append(out, seed...)
	return append(out, ciphertext...), nil
}

func hongguoLVTTDecrypt(raw []byte) ([]byte, error) {
	if len(raw) < 38+aes.BlockSize {
		return nil, errors.New("红果 tt 数据过短")
	}
	seed := raw[6:38]
	salt, err := hex.DecodeString(hongguoPlayURLSalt)
	if err != nil {
		return nil, err
	}
	inner := sha512.Sum512(seed)
	derived := sha512.Sum512(append(append([]byte(nil), inner[:]...), salt...))
	block, err := aes.NewCipher(derived[:16])
	if err != nil {
		return nil, err
	}
	ciphertext := raw[38:]
	if len(ciphertext)%aes.BlockSize != 0 {
		return nil, errors.New("红果 tt 数据长度异常")
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, derived[16:32]).CryptBlocks(plain, ciphertext)
	pad := int(plain[len(plain)-1])
	if pad < 1 || pad > aes.BlockSize || pad > len(plain) {
		return nil, errors.New("红果 tt 数据填充异常")
	}
	plain = plain[:len(plain)-pad]
	if len(plain) < 64 {
		return nil, errors.New("红果 tt 数据过短")
	}
	reader, err := gzip.NewReader(bytes.NewReader(plain[64:]))
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(io.LimitReader(reader, 4<<20))
}

func hongguoLVFormEncode(pairs [][2]string) string {
	sorted := append([][2]string(nil), pairs...)
	sort.Slice(sorted, func(a, b int) bool { return sorted[a][0] < sorted[b][0] })
	encode := func(value string) string {
		var builder strings.Builder
		for _, b := range []byte(value) {
			switch {
			case b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9':
				builder.WriteByte(b)
			case strings.ContainsRune("-_.!~*'()", rune(b)):
				builder.WriteByte(b)
			case b == ' ':
				builder.WriteByte('+')
			default:
				fmt.Fprintf(&builder, "%%%02X", b)
			}
		}
		return builder.String()
	}
	parts := make([]string, 0, len(sorted))
	for _, pair := range sorted {
		parts = append(parts, encode(pair[0])+"="+encode(pair[1]))
	}
	return strings.Join(parts, "&")
}

type hongguoLVIdentity struct {
	DeviceID string
	IID      string
	CDID     string
	OpenUDID string
	EGDI     string
	At       time.Time
}

var hgLVState struct {
	sync.Mutex
	identity  *hongguoLVIdentity
	failUntil time.Time
	lastErr   error
}

func (downloader *Downloader) hongguoLVRegisterAt(ctx context.Context, base string) (*hongguoLVIdentity, error) {
	cdid := uuidLike()
	clientUDID := uuidLike()
	openUDID := strings.ReplaceAll(uuidLike(), "-", "")[:16]
	stamp := time.Now().UnixMilli()
	header := map[string]any{
		"aid": 8662, "access": "wifi", "app_version": "7.3.9.32", "app_version_minor": "7.3.9.32", "channel": "xiaomi_8662_64",
		"device_brand": "Xiaomi", "device_manufacturer": "Xiaomi", "device_model": "23127PN0CC", "device_category": "phone", "device_platform": "android",
		"os": "Android", "os_api": 34, "os_version": "14", "density_dpi": 460, "display_density": "xxxhdpi", "resolution": "2670x1200",
		"language": "zh", "timezone": 8, "tz_name": "Asia/Shanghai", "tz_offset": 28800, "region": "CN", "package": "com.phoenix.read",
		"version_code": 73932, "manifest_version_code": 73932, "update_version_code": 73932, "apk_first_install_time": stamp,
		"cdid": cdid, "clientudid": clientUDID, "openudid": openUDID, "cpu_abi": "arm64-v8a", "display_name": "红果免费短剧",
		"sdk_version": "3.7.2", "sdk_target_version": 29, "sdk_flavor": "china", "guest_mode": 0, "is_system_app": 0, "not_request_sender": 0, "oaid_may_support": true,
		"ipv6_list": []any{}, "sim_serial_number": []any{}, "device_id": "0", "install_id": "0", "req_id": clientUDID,
		"oaid":   map[string]any{"req_id": cdid, "hw_id_version_code": "0", "take_ms": "6", "is_track_limited": "false", "query_times": "1", "id": cdid, "time": strconv.FormatInt(stamp-200, 10)},
		"custom": map[string]any{"is_android_fold": 0, "filter_warn": 0, "web_ua": "", "is_android_pad": 0, "client_ipv4": ""},
	}
	payload, err := json.Marshal(map[string]any{"magic_tag": "ss_app_log", "header": header, "_gen_time": stamp})
	if err != nil {
		return nil, err
	}
	seed := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, seed); err != nil {
		return nil, err
	}
	body, err := hongguoLVTTEncrypt(payload, seed)
	if err != nil {
		return nil, err
	}
	ts := stamp / 1000
	query := hongguoLVFormEncode([][2]string{
		{"channel", "xiaomi_8662_64"}, {"cdid", cdid}, {"openudid", openUDID}, {"version_code", "73932"}, {"version_name", "7.3.9.32"},
		{"device_platform", "android"}, {"os", "android"}, {"ssmix", "a"}, {"device_type", "23127PN0CC"}, {"device_brand", "Xiaomi"},
		{"language", "zh"}, {"os_api", "34"}, {"os_version", "14"}, {"manifest_version_code", "73932"}, {"resolution", "1200*2670"},
		{"dpi", "460"}, {"update_version_code", "73932"}, {"host_abi", "arm64-v8a"}, {"dragon_device_type", "phone"}, {"pv_player", "73932"},
		{"compliance_status", "0"}, {"need_personal_recommend", "1"}, {"player_so_load", "1"}, {"is_android_pad_screen", "0"},
		{"tt_data", "a"}, {"ts", strconv.FormatInt(ts, 10)}, {"_rticket", strconv.FormatInt(stamp, 10)}, {"package", "com.phoenix.read"},
	})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/service/2/device_register/?"+query, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	var nonceBytes [2]byte
	_, _ = rand.Read(nonceBytes[:])
	nonce := binary.LittleEndian.Uint16(nonceBytes[:])
	stub := md5.Sum(body)
	var argusBuf [4]byte
	binary.LittleEndian.PutUint32(argusBuf[:], uint32(ts))
	request.Header.Set("User-Agent", hongguoLVRegisterUA)
	request.Header.Set("Content-Type", "application/octet-stream;tt-data=a")
	request.Header.Set("Accept", "application/json; charset=utf-8,application/x-protobuf")
	request.Header.Set("Content-Encoding", "gzip")
	request.Header.Set("X-Tt-Request-Tag", "t=0;n=1")
	request.Header.Set("Log-Encode-Type", "gzip")
	request.Header.Set("Lc", "102")
	request.Header.Set("Sdk-Version", "2")
	request.Header.Set("Passport-Sdk-Version", "60755")
	request.Header.Set("Passport-Sdk-Settings", "device_transfer_s_0,device_transfer_ab_1")
	request.Header.Set("X-SS-DP", "8662")
	request.Header.Set("X-Vc-Bdturing-Sdk-Version", "4.0.3.cn")
	request.Header.Set("X-Tt-Store-Region", "cn")
	request.Header.Set("X-Tt-Store-Region-Src", "did")
	request.Header.Set("X-Khronos", strconv.FormatInt(ts, 10))
	request.Header.Set("X-Argus", base64.StdEncoding.EncodeToString(argusBuf[:]))
	request.Header.Set("X-SS-Req-Ticket", strconv.FormatInt(stamp, 10))
	request.Header.Set("X-SS-STUB", hex.EncodeToString(stub[:]))
	request.Header.Set("X-Gorgon", hongguoLVGorgon(query, body, ts, nonce))
	response, err := downloader.doPreparedCatalogRequest(request, 20*time.Second, nil)
	if err != nil {
		return nil, err
	}
	content, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	response.Body.Close()
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("红果 LV 设备注册 HTTP %d", response.StatusCode)
	}
	if len(content) >= 6 && bytes.Equal(content[:6], []byte{0x74, 0x63, 5, 0x10, 0, 0}) {
		decoded, decErr := hongguoLVTTDecrypt(content)
		if decErr != nil {
			return nil, decErr
		}
		content = decoded
	} else if response.Header.Get("Content-Encoding") == "gzip" && len(content) > 0 {
		if reader, gzErr := gzip.NewReader(bytes.NewReader(content)); gzErr == nil {
			if decoded, readErr := io.ReadAll(io.LimitReader(reader, 4<<20)); readErr == nil {
				content = decoded
			}
			reader.Close()
		}
	}
	var parsed map[string]any
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.UseNumber()
	if err := decoder.Decode(&parsed); err != nil {
		return nil, errors.New("红果 LV 设备注册返回格式异常")
	}
	deviceID := hongguoGDResponseID(parsed, "device_id")
	installID := hongguoGDResponseID(parsed, "install_id")
	if deviceID == "" || installID == "" {
		return nil, errors.New("红果 LV 设备注册未返回设备标识")
	}
	identity := &hongguoLVIdentity{
		DeviceID: deviceID, IID: installID, CDID: cdid, OpenUDID: openUDID,
		EGDI: mapString(parsed, "klink_egdi", "egdi"), At: time.Now(),
	}
	activate := fmt.Sprintf("https://log5-applog-lf.fqnovel.com/service/2/app_alert_check/?aid=8662&app_name=novelread&channel=xiaomi_8662_64&device_id=%s&iid=%s&device_platform=android&os=android&version_code=73932&version_name=7.3.9.32&_rticket=%d",
		deviceID, installID, time.Now().UnixMilli())
	if actRequest, actErr := http.NewRequestWithContext(ctx, http.MethodGet, activate, nil); actErr == nil {
		actRequest.Header.Set("User-Agent", hongguoLVRegisterUA)
		if actResponse, actErr := downloader.doPreparedCatalogRequest(actRequest, 10*time.Second, nil); actErr == nil {
			io.Copy(io.Discard, io.LimitReader(actResponse.Body, 64<<10))
			actResponse.Body.Close()
		}
	}
	return identity, nil
}

func (downloader *Downloader) hongguoLVIdentityPath() string {
	if downloader.cfg.dataDir == "" {
		return ""
	}
	return filepath.Join(downloader.cfg.dataDir, "hongguo-lv-identity.json")
}

func (downloader *Downloader) hongguoLVIdentity(ctx context.Context, force bool) (*hongguoLVIdentity, error) {
	hgLVState.Lock()
	if !force && hgLVState.identity == nil {
		if path := downloader.hongguoLVIdentityPath(); path != "" {
			if content, err := os.ReadFile(path); err == nil {
				stored := &hongguoLVIdentity{}
				if json.Unmarshal(content, stored) == nil && stored.DeviceID != "" && stored.IID != "" {
					hgLVState.identity = stored
				}
			}
		}
	}
	if !force && hgLVState.identity != nil && time.Since(hgLVState.identity.At) < hongguoLVIdentityTTL {
		identity := hgLVState.identity
		hgLVState.Unlock()
		return identity, nil
	}
	if time.Now().Before(hgLVState.failUntil) && hgLVState.lastErr != nil {
		err := hgLVState.lastErr
		hgLVState.Unlock()
		return nil, err
	}
	hgLVState.Unlock()
	var lastErr error
	for _, host := range hongguoLVRegisterHosts {
		identity, err := downloader.hongguoLVRegisterAt(ctx, host)
		if err == nil {
			hgLVState.Lock()
			hgLVState.identity = identity
			hgLVState.lastErr = nil
			hgLVState.failUntil = time.Time{}
			hgLVState.Unlock()
			if path := downloader.hongguoLVIdentityPath(); path != "" {
				if content, marshalErr := json.Marshal(identity); marshalErr == nil {
					_ = os.MkdirAll(filepath.Dir(path), 0o755)
					_ = os.WriteFile(path, content, 0o600)
				}
			}
			return identity, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	hgLVState.Lock()
	hgLVState.failUntil = time.Now().Add(10 * time.Second)
	hgLVState.lastErr = lastErr
	hgLVState.Unlock()
	return nil, lastErr
}

func hongguoLVQuery(identity *hongguoLVIdentity) map[string]string {
	values := map[string]string{
		"device_platform": "android", "os": "android", "ssmix": "a", "cdid": identity.CDID, "channel": "vivo_8662_64", "aid": "8662", "app_name": "novelread",
		"version_code": "74332", "version_name": "7.4.3.32", "manifest_version_code": "74332", "update_version_code": "74332", "resolution": "1920*1080", "dpi": "280",
		"device_type": "PGT-AN10", "device_brand": "HONOR", "language": "zh", "os_api": "31", "os_version": "12", "ac": "wifi", "host_abi": "arm64-v8a",
		"dragon_device_type": "phone", "pv_player": "74332", "compliance_status": "0", "need_personal_recommend": "1", "player_so_load": "1", "is_android_pad_screen": "0",
		"rom_version": "V417IR+release-keys", "iid": identity.IID, "device_id": identity.DeviceID,
	}
	if identity.EGDI != "" {
		values["klink_egdi"] = identity.EGDI
	}
	return values
}

func signHongguoLV(base string, values map[string]string, body []byte, nowMs int64) (string, map[string]string, error) {
	signedURL, headers, err := signHongguoPlaybackV5(base, values, body, nowMs, nil)
	if err != nil {
		return "", nil, err
	}
	query := signedURL
	if at := strings.Index(signedURL, "?"); at >= 0 {
		query = signedURL[at+1:]
	}
	ts, _ := strconv.ParseInt(headers["X-Khronos"], 10, 64)
	aid, _ := strconv.ParseInt(hongguoLVQueryParam(query, "aid"), 10, 64)
	if aid == 0 {
		aid = 8662
	}
	stub := ""
	if len(body) > 0 {
		sum := md5.Sum(body)
		stub = hex.EncodeToString(sum[:])
	}
	var randFieldBytes [4]byte
	_, _ = rand.Read(randFieldBytes[:])
	var ladonRandom [4]byte
	_, _ = rand.Read(ladonRandom[:])
	var nonceBytes [2]byte
	_, _ = rand.Read(nonceBytes[:])
	var gorgonBody []byte
	if len(body) > 0 {
		gorgonBody = body
	}
	headers["X-Gorgon"] = hongguoLVGorgon(query, gorgonBody, ts, binary.LittleEndian.Uint16(nonceBytes[:]))
	headers["X-Argus"] = hongguoLVArgus(query, stub, ts, aid,
		hongguoLVQueryParam(query, "device_id"), hongguoLVQueryParam(query, "iid"),
		binary.LittleEndian.Uint32(randFieldBytes[:]))
	headers["X-Ladon"] = hongguoLVLadon(ts, aid, ladonRandom[:])
	headers["X-Xs-From-Web"] = "0"
	if body != nil {
		headers["Content-Type"] = "application/json; charset=utf-8"
	}
	return signedURL, headers, nil
}

func (downloader *Downloader) hongguoLVDo(ctx context.Context, method, base string, values map[string]string, body []byte, ua string) ([]byte, error) {
	signedURL, headers, err := signHongguoLV(base, values, body, time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, signedURL, reader)
	if err != nil {
		return nil, err
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	request.Header.Set("User-Agent", ua)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Encoding", "gzip")
	}
	response, err := downloader.doPreparedCatalogRequest(request, 15*time.Second, nil)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	content, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("红果 LV 取流 HTTP %d", response.StatusCode)
	}
	return content, nil
}

func (downloader *Downloader) hongguoLVFetch(ctx context.Context, videoID, route string, identity *hongguoLVIdentity) (providerMedia, error) {
	values := hongguoLVQuery(identity)
	var content []byte
	var err error
	if route == "single" {
		payload, marshalErr := json.Marshal(map[string]any{
			"biz_param": map[string]any{
				"detail_page_version": 0, "device_level": 1, "need_all_video_definition": true, "need_mp4_align": false,
				"use_os_player": false, "use_server_dns": false, "video_platform": 3,
			},
			"video_id": videoID,
		})
		if marshalErr != nil {
			return providerMedia{}, marshalErr
		}
		body, gzipErr := hongguoGDGzip(payload)
		if gzipErr != nil {
			return providerMedia{}, gzipErr
		}
		content, err = downloader.hongguoLVDo(ctx, http.MethodPost, hongguoLVSingleBase, values, body, hongguoLVPlayUA)
	} else {
		values["video_id"] = videoID
		values["video_id_type"] = "0"
		values["device_level"] = "1"
		values["need_all_video_definition"] = "true"
		values["need_mp4_align"] = "false"
		values["use_os_player"] = "false"
		values["video_platform"] = "1024"
		values["source"] = "0"
		values["from_video_id"] = ""
		content, err = downloader.hongguoLVDo(ctx, http.MethodGet, hongguoLVTabBase, values, nil, hongguoLVTabUA)
	}
	if err != nil {
		return providerMedia{}, err
	}
	return hongguoGDParseMedia(content, videoID)
}

func (downloader *Downloader) resolveHongguoPlaybackLV(ctx context.Context, videoID string) (providerMedia, error) {
	var lastErr error = errHongguoEmptyBody
	for _, route := range []string{"videotab", "single"} {
		identity, err := downloader.hongguoLVIdentity(ctx, false)
		if err != nil {
			return providerMedia{}, err
		}
		media, err := downloader.hongguoLVFetch(ctx, videoID, route, identity)
		if err == nil {
			return media, nil
		}
		lastErr = err
		if errors.Is(err, errHongguoEmptyBody) {
			if fresh, freshErr := downloader.hongguoLVIdentity(ctx, true); freshErr == nil {
				media, err = downloader.hongguoLVFetch(ctx, videoID, route, fresh)
				if err == nil {
					return media, nil
				}
				lastErr = err
			}
		}
		if ctx.Err() != nil {
			return providerMedia{}, ctx.Err()
		}
	}
	return providerMedia{}, lastErr
}
