package core

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// 分支 0 固定熵向量：泛化出分支参数前抓取，改动后必须字节一致。
func TestHGAccountSignBranch0Unchanged(t *testing.T) {
	pairs := [][2]string{{"aid", "8662"}, {"device_id", "1234567890123456"}, {"version_name", "7.3.5.32"}}
	entropy := make([]byte, 24)
	for i := range entropy {
		entropy[i] = byte(i*7 + 3)
	}
	query, headers, err := hgCurSign(pairs, 1798391670123, "1234567890123456", "7.3.5.32", []byte(`{"a":1}`), entropy)
	if err != nil {
		t.Fatal(err)
	}
	if query != "aid=8662&device_id=1234567890123456&version_name=7.3.5.32&ts=1798391670&_rticket=1798391670123" {
		t.Errorf("query drifted: %s", query)
	}
	want := map[string]string{
		"x-argus":         "dkcxaw==",
		"x-gorgon":        "8404030a010194972164fdc150bdc99edaa86f33b47b2cf970f4",
		"x-helios":        "HyYtNHCNRapvWf91oocg8SzbqWgisSibiygo7//QXECJl0K9",
		"x-khronos":       "1798391670",
		"x-ladon":         "ieGsWQ==",
		"x-medusa":        "c0cxa1sMfqE/MjwoSfKfR1Qq/T07QgAB7YpXVmVogT0JGDe76mXj8WedUw8KS+kYF2QNOt186xVAtMBsPCcBHjbAx4v8gQRX1qt0xcgm2dVklTYtktMcrfpo58Rrt4Pj+AER4ffOTby3J7Joxe7PTze1rA1KHzAkZkBTrZQl2KUewS/to8UPfHJhvn83f63jSW9H44rsudqEW6XDidGTzqlKSLBeXRMn8sOt7L0xc3igIlWWWkDdGFZbNjh5tpfSJMlGwPsE74TQCWxAug6ub3EkTETMEuigdr9gNY6EcG4yGkWUcDV3u9SyTGaDja1caZ/9k3BL6IM8gRG27l+D8+2PxZo8k2nPf52cLdpv2613J3Z3wM932cAs0cfgVnfjAcxgkqO1OWrXuid7TmBnY2ErCGrce4oxzjdCN9/xcggdAyxHAxTFunaisWR9fmyxSUi7RnowA5ix7o5J59/r1bfk//235P/9SVA=",
		"x-ss-req-ticket": "1798391670123",
		"x-ss-stub":       "bb6cb5c68df4652941caf652a366f2d8",
	}
	for name, expected := range want {
		if headers[name] != expected {
			t.Errorf("header %s drifted:\n got %s\nwant %s", name, headers[name], expected)
		}
	}
	// 显式分支 0 与默认入口一致。
	query2, headers2, err := hgCurSignBranch(pairs, 1798391670123, "1234567890123456", "7.3.5.32", []byte(`{"a":1}`), entropy, 0)
	if err != nil {
		t.Fatal(err)
	}
	if query2 != query || headers2["x-medusa"] != headers["x-medusa"] {
		t.Error("explicit branch 0 differs from default")
	}
}

// 分支 2 factor 与 GuoDuo JS branch2F13 的 oracle 向量对齐。
func TestHGAccountFactorBranch2Oracle(t *testing.T) {
	input := make([]byte, 52)
	for i := 0; i < 32; i++ {
		input[i] = byte(i*37 + 11)
	}
	for i := 0; i < 16; i++ {
		input[32+i] = byte(i*53 + 7)
	}
	seconds := uint32(1798391671)
	copy(input[48:], hgCurLE32(seconds))
	iv := hgCurGetIV(0x20230928, input)
	if iv&15 != 14 {
		t.Fatalf("fixture iv low = %d, want 14 (branch 2)", iv&15)
	}
	got := hex.EncodeToString(hgCurFactorBranch2(input, seconds, iv))
	if got != "b46ffba31a44bed3b719f9f23651d0fcaca8b589" {
		t.Errorf("branch2 factor = %s, want JS oracle b46ffba31a44bed3b719f9f23651d0fcaca8b589", got)
	}
}

// 分支 2 签名选出的 ticket 必须落在分支 2。
func TestHGAccountSignBranch2Selector(t *testing.T) {
	pairs := [][2]string{{"aid", "8662"}, {"device_id", "1234567890123456"}}
	entropy := make([]byte, 24)
	for i := range entropy {
		entropy[i] = byte(i*11 + 5)
	}
	body := []byte(`{"book_id_list":["1"]}`)
	query, headers, err := hgCurSignBranch(pairs, 1798391670123, "1234567890123456", "7.3.5.32", body, entropy, 2)
	if err != nil {
		t.Fatal(err)
	}
	if headers["x-medusa"] == "" || headers["x-gorgon"] == "" {
		t.Fatal("branch2 headers missing")
	}
	hash := hgCurSM3([]byte(query))
	md5sum := md5.Sum(body)
	// ts 取 query 里的 _rticket 秒数（ticket 搜索可能跨秒）。
	var ticket int64
	for _, part := range strings.Split(query, "&") {
		if strings.HasPrefix(part, "_rticket=") {
			ticket, _ = strconv.ParseInt(strings.TrimPrefix(part, "_rticket="), 10, 64)
		}
	}
	input := append(append(append([]byte{}, hash...), md5sum[:]...), hgCurLE32(uint32(ticket/1000))...)
	if selector := hgCurGetIV(0x20230928, input) & 15; selector%3 != 2 {
		t.Errorf("branch2 sign selector = %d, want %%3==2", selector)
	}
	if _, _, err := hgCurSignBranch(pairs, 1798391670123, "1234567890123456", "7.3.5.32", body, entropy, 1); err == nil {
		t.Error("branch 1 should be rejected")
	}
}

func TestHGAccountPhoneHelpers(t *testing.T) {
	if got := hgNormalizeCNPhone("138 0013 8000"); got != "+8613800138000" {
		t.Errorf("normalize = %q", got)
	}
	if got := hgNormalizeCNPhone("+8613800138000"); got != "+8613800138000" {
		t.Errorf("normalize +86 = %q", got)
	}
	if got := hgNormalizeCNPhone("12345"); got != "" {
		t.Errorf("normalize short = %q", got)
	}
	if got := hgXor5("24"); got != "3731" {
		t.Errorf("xor5(24) = %q, want 3731", got)
	}
}

func TestHGAccountInternationalPhoneAndWireFormat(t *testing.T) {
	cases := []struct {
		raw, canonical, wire string
		valid                bool
	}{
		{"13800138000", "+8613800138000", "+8613800138000", true},
		{"+86 138 0013 8000", "+8613800138000", "+8613800138000", true},
		{"+8612800138000", "", "", false},
		{"+8109012345678", "+8109012345678", "+81090 1234 5678", true},
		{"+81 90-1234-5678", "+819012345678", "+81901 2345 678", true},
		{"+8112345678", "", "", false},
		{"+85261234567", "+85261234567", "+8526123 4567", true},
		{"+85366123456", "+85366123456", "+8536612 3456", true},
		{"+886912345678", "+886912345678", "+886912 3456 78", true},
		{"+600123456789", "+600123456789", "+60012 3456 789", true},
		{"+60123456789", "+60123456789", "+60123 4567 89", true},
		{"+6581234567", "+6581234567", "+658123 4567", true},
		{"+628123456789012", "+628123456789012", "+62812 345 678 901 2", true},
		{"+95912345678", "+95912345678", "+95912 3456 78", true},
		{"+639123456789", "+639123456789", "+63912 3456 789", true},
		{"+84912345678", "+84912345678", "+84912 3456 78", true},
		{"+85512345678", "+85512345678", "+855123 456 78", true},
		{"+8201012345678", "+8201012345678", "+82010 1234 5678", true},
		{"+971501234567", "+971501234567", "+971501 234 567", true},
		{"+14155551234", "+14155551234", "+14155551234", true},
		{"+12345", "", "", false},
	}
	for _, tc := range cases {
		got, err := hgNormalizePhone(tc.raw)
		if (err == nil) != tc.valid || got != tc.canonical {
			t.Errorf("hgNormalizePhone(%q) = (%q, %v), want (%q, valid=%v)", tc.raw, got, err, tc.canonical, tc.valid)
			continue
		}
		if !tc.valid {
			continue
		}
		if wire := hgPassportWirePhone(got); wire != tc.wire {
			t.Errorf("hgPassportWirePhone(%q) = %q, want %q", got, wire, tc.wire)
		}
		if form := hgPhoneForm(got).Get("mobile"); form != hgXor5(tc.wire) {
			t.Errorf("hgPhoneForm(%q) mobile = %q, want xor5(%q)", got, form, tc.wire)
		}
	}
}

// 向量来源：aston314/hongguo-tv core/cmd/hongguotv/testdata/passport-international-v124.json
// （对照 hongguo-player v1.2.4 mode-4 的独立 Python RC4 向量）。
func TestHGAccountInternationalSignVectors(t *testing.T) {
	vectors := []struct {
		query, body, gorgon, argus, ladon string
		ts                                uint32
		nonce                             uint16
	}{
		{
			query: "aid=8662&_rticket=1700000000123",
			body:  "mobile=2e3d3037333437362531303332&mix_mode=1",
			ts:    1700000000, nonce: 17767,
			gorgon: "84046745400107befaaa090287763014e58993aa0d31128cabba",
			argus:  "APFTZQ==", ladon: "ZVPxAA==",
		},
		{
			query: "aid=8662&device_id=7000000000000000001",
			body:  "",
			ts:    1700000001, nonce: 4660,
			gorgon: "840434124001cc6c74159676b409faaf9a63085f75ace5d17743",
			argus:  "AfFTZQ==", ladon: "ZVPxAQ==",
		},
		{
			query: "aid=8662&iid=7000000000000000002",
			body:  "code=343736313033&mobile=2e3d333334373625313033323d",
			ts:    1791994999, nonce: 65535,
			gorgon: "8404ffff4001c2bd97403d84840808fb85d22a58a82f5df7c697",
			argus:  "d6zPag==", ladon: "as+sdw==",
		},
	}
	for _, v := range vectors {
		if got := hgInternationalGorgon(v.query, []byte(v.body), v.ts, v.nonce); got != v.gorgon {
			t.Errorf("gorgon = %s, want %s", got, v.gorgon)
		}
		var pairs [][2]string
		q, _ := url.ParseQuery(v.query)
		for k, vs := range q {
			pairs = append(pairs, [2]string{k, vs[0]})
		}
		raw, headers, err := hgSignInternationalPassport(pairs, []byte(v.body), int64(v.ts)*1000+123, nil)
		if err != nil {
			t.Fatal(err)
		}
		if headers["X-Argus"] != v.argus || headers["X-Ladon"] != v.ladon || headers["X-Medusa"] != "" {
			t.Fatalf("headers mismatch: argus=%s ladon=%s medusa=%s", headers["X-Argus"], headers["X-Ladon"], headers["X-Medusa"])
		}
		gorgonBytes, err := hex.DecodeString(headers["X-Gorgon"])
		if err != nil || len(gorgonBytes) != 26 {
			t.Fatalf("bad gorgon %q", headers["X-Gorgon"])
		}
		nonce := binary.LittleEndian.Uint16(gorgonBytes[2:4])
		if got := hgInternationalGorgon(raw, []byte(v.body), v.ts, nonce); got != headers["X-Gorgon"] {
			t.Errorf("signed gorgon does not bind query/body")
		}
		argusBytes, _ := base64.StdEncoding.DecodeString(headers["X-Argus"])
		ladonBytes, _ := base64.StdEncoding.DecodeString(headers["X-Ladon"])
		if binary.LittleEndian.Uint32(argusBytes) != v.ts || binary.BigEndian.Uint32(ladonBytes) != v.ts {
			t.Errorf("timestamp mismatch")
		}
		if len(v.body) > 0 {
			sum := md5.Sum([]byte(v.body))
			if headers["X-SS-STUB"] != strings.ToUpper(hex.EncodeToString(sum[:])) {
				t.Errorf("stub mismatch")
			}
		} else if headers["X-SS-STUB"] != "" {
			t.Errorf("unexpected stub for empty body")
		}
	}
}

type hgTestRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn hgTestRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func hgTestJSONResponse(body string, cookies ...string) *http.Response {
	header := http.Header{"Content-Type": []string{"application/json"}}
	for _, c := range cookies {
		header.Add("Set-Cookie", c)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// 验证：海外号（+81）发码遇到 1108 人机验证后，复用同一设备直接提交手机 App 获取的验证码登录（含 MFA），
// 且非 +86 走 mode-4 国际签名与空格分组、+86 保持原 Medusa 分支 0 签名。
func TestHGAccountInternationalAppCodeFallbackAndMFA(t *testing.T) {
	hgAccountState.Lock()
	hgAccountState.loadedPath = ""
	hgAccountState.session = nil
	hgAccountState.phone = nil
	hgAccountState.qr = nil
	hgAccountState.Unlock()
	t.Cleanup(func() {
		hgAccountState.Lock()
		hgAccountState.loadedPath = ""
		hgAccountState.session = nil
		hgAccountState.phone = nil
		hgAccountState.Unlock()
	})

	var registerCount int
	var paths []string
	var sawSendDeviceID, sawLoginDeviceID string
	client := &http.Client{Transport: hgTestRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/service/2/device_register/":
			registerCount++
			return hgTestJSONResponse(`{"device_id_str":"7000000000000000101","install_id_str":"7000000000000000202"}`), nil
		case "/passport/mobile/send_code/v1/":
			sawSendDeviceID = r.URL.Query().Get("device_id")
			if r.Header.Get("X-Medusa") != "" || r.Header.Get("X-Argus") == "" || r.Header.Get("X-TT-Trace-Id") == "" {
				t.Errorf("send_code for +81 used wrong signature headers")
			}
			body, _ := io.ReadAll(r.Body)
			form, _ := url.ParseQuery(string(body))
			if form.Get("mobile") != hgXor5("+81090 1234 5678") {
				t.Errorf("send_code mobile = %q, want xor5(+81090 1234 5678)", form.Get("mobile"))
			}
			return hgTestJSONResponse(`{"message":"error","data":{"error_code":1108,"description":"需要人机验证"}}`), nil
		case "/passport/mobile/sms_login/":
			sawLoginDeviceID = r.URL.Query().Get("device_id")
			if r.Header.Get("X-Medusa") != "" || r.Header.Get("X-Argus") == "" {
				t.Errorf("sms_login for +81 used wrong signature headers")
			}
			body, _ := io.ReadAll(r.Body)
			form, _ := url.ParseQuery(string(body))
			if form.Get("mobile") != hgXor5("+81090 1234 5678") || form.Get("code") != hgXor5("012345") {
				t.Errorf("sms_login lost mobile format or leading-zero code")
			}
			if form.Get("verify_ticket") == "" {
				return hgTestJSONResponse(`{"message":"error","data":{"error_code":1057,"encrypt_uid":"enc1","sms_code_key":"key1","event_params":{"log_id":"log1"},"verify_ways":[{"verify_way":"upsms","channel_mobile":"10690000","sms_content":"YZM"}]}}`), nil
			}
			return hgTestJSONResponse(`{"message":"success","data":{"user_id_str":"90001"}}`, "sessionid=s123; Path=/"), nil
		case "/passport/upsms/verify/":
			if r.Header.Get("X-Medusa") != "" || r.Header.Get("X-Argus") == "" {
				t.Errorf("upsms verify for +81 used wrong signature headers")
			}
			return hgTestJSONResponse(`{"message":"success","data":{"ticket":"tkt1"}}`), nil
		case "/reading/user/info/v1/":
			return hgTestJSONResponse(`{"code":0,"data":{"biz_user_id":"90001","user_name":"日本测试用户"}}`), nil
		default:
			t.Fatalf("unexpected request path: %s", r.URL.Path)
			return nil, nil
		}
	})}

	downloader := &Downloader{cfg: Config{dataDir: t.TempDir()}, client: client}
	ctx := context.Background()

	// 1. 发码遇 1108 人机验证：报错带 1108，同时保留已注册设备供 App 取码兜底。
	_, err := downloader.hgPhoneSend(ctx, "+8109012345678")
	if err == nil || !strings.Contains(err.Error(), "1108") {
		t.Fatalf("sendCode err = %v, want error containing 1108", err)
	}
	// 2. 直接用红果 App 收到的验证码（含前导 0）登录 → 触发上行短信 MFA，且复用发码设备。
	step, err := downloader.hgPhoneLogin(ctx, "+8109012345678", "012345")
	if err != nil || step["status"] != "mfa" || step["mfaNumber"] != "10690000" {
		t.Fatalf("phoneLogin = (%+v, %v), want mfa", step, err)
	}
	if registerCount != 1 || sawSendDeviceID != sawLoginDeviceID {
		t.Errorf("device not reused across 1108 fallback: registers=%d send=%q login=%q", registerCount, sawSendDeviceID, sawLoginDeviceID)
	}
	// 3. MFA 校验通过 → 完成登录并落盘。
	done, err := downloader.hgPhoneVerify(ctx)
	if err != nil || done["status"] != "signed-in" || done["name"] != "日本测试用户" {
		t.Fatalf("phoneVerify = (%+v, %v), want signed-in", done, err)
	}
}

// 验证：跳过 sendCode，直接传海外号 + 红果 App 验证码也能按需注册设备完成登录。
func TestHGAccountDirectAppCodeLoginWithoutSend(t *testing.T) {
	hgAccountState.Lock()
	hgAccountState.loadedPath = ""
	hgAccountState.session = nil
	hgAccountState.phone = nil
	hgAccountState.Unlock()
	t.Cleanup(func() {
		hgAccountState.Lock()
		hgAccountState.loadedPath = ""
		hgAccountState.session = nil
		hgAccountState.phone = nil
		hgAccountState.Unlock()
	})

	var sawCNMedusa bool
	client := &http.Client{Transport: hgTestRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/service/2/device_register/":
			return hgTestJSONResponse(`{"device_id_str":"7000000000000000301","install_id_str":"7000000000000000402"}`), nil
		case "/passport/mobile/sms_login/":
			body, _ := io.ReadAll(r.Body)
			form, _ := url.ParseQuery(string(body))
			if form.Get("mobile") == hgXor5("+8613800138000") {
				sawCNMedusa = r.Header.Get("X-Medusa") != ""
			}
			return hgTestJSONResponse(`{"message":"success","data":{"user_id_str":"90002"}}`, "sessionid=s456; Path=/"), nil
		case "/reading/user/info/v1/":
			return hgTestJSONResponse(`{"code":0,"data":{"biz_user_id":"90002","user_name":"直登用户"}}`), nil
		default:
			t.Fatalf("unexpected request path: %s", r.URL.Path)
			return nil, nil
		}
	})}
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir()}, client: client}
	ctx := context.Background()

	// 未调用 sendCode 直接用 +81 + App 验证码登录。
	done, err := downloader.hgPhoneLogin(ctx, "+819012345678", "123456")
	if err != nil || done["status"] != "signed-in" {
		t.Fatalf("direct +81 login = (%+v, %v), want signed-in", done, err)
	}
	// 切回 +86 号码：仍走原 Medusa 分支 0 签名。
	doneCN, err := downloader.hgPhoneLogin(ctx, "13800138000", "654321")
	if err != nil || doneCN["status"] != "signed-in" || !sawCNMedusa {
		t.Fatalf("direct +86 login = (%+v, %v) sawCNMedusa=%v", doneCN, err, sawCNMedusa)
	}
}

// 并发安全验证：多协程同时调用同一手机号的发码/登录/校验，-race 下不得出现 map 并发读写或 nil 解引用。
func TestHGAccountPhoneConcurrentSafety(t *testing.T) {
	hgAccountState.Lock()
	hgAccountState.loadedPath = ""
	hgAccountState.session = nil
	hgAccountState.phone = nil
	hgAccountState.Unlock()
	t.Cleanup(func() {
		hgAccountState.Lock()
		hgAccountState.loadedPath = ""
		hgAccountState.session = nil
		hgAccountState.phone = nil
		hgAccountState.Unlock()
	})

	client := &http.Client{Transport: hgTestRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/service/2/device_register/":
			return hgTestJSONResponse(`{"device_id_str":"7000000000000000501","install_id_str":"7000000000000000602"}`), nil
		case "/passport/mobile/send_code/v1/":
			return hgTestJSONResponse(`{"message":"error","data":{"error_code":1105,"description":"滑动滑块进行验证"}}`, "store-region=cn; Path=/"), nil
		case "/passport/mobile/sms_login/":
			return hgTestJSONResponse(`{"message":"error","data":{"error_code":1057,"encrypt_uid":"enc1","sms_code_key":"key1","event_params":{"log_id":"log1"},"verify_ways":[{"verify_way":"upsms","channel_mobile":"10690000","sms_content":"YZM"}]}}`, "tt_csrf=abc; Path=/"), nil
		case "/passport/upsms/verify/":
			return hgTestJSONResponse(`{"message":"error","data":{"error_code":1045}}`), nil
		default:
			return hgTestJSONResponse(`{"code":0,"data":{}}`), nil
		}
	})}
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir()}, client: client}
	ctx := context.Background()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(3)
		go func() {
			defer wg.Done()
			_, _ = downloader.hgPhoneSend(ctx, "+8109012345678")
		}()
		go func() {
			defer wg.Done()
			_, _ = downloader.hgPhoneLogin(ctx, "+8109012345678", "012345")
		}()
		go func() {
			defer wg.Done()
			_, _ = downloader.hgPhoneVerify(ctx)
		}()
	}
	wg.Wait()
	hgAccountState.Lock()
	gotPhone := ""
	if hgAccountState.phone != nil {
		gotPhone = hgAccountState.phone.phone
	}
	hgAccountState.Unlock()
	if gotPhone != "+8109012345678" {
		t.Fatalf("concurrent phone state = %q, want +8109012345678", gotPhone)
	}
}

func TestHGAccountParseHistory(t *testing.T) {
	payload, err := hgAccountDecodeJSON([]byte(`{"code":0,"data":{"data_list":[
		{"book_id_str":"7698294694886788121","book_name":"和离后我带女儿横扫魔域","thumb_url":"https://p3-reading-sign.fqnovelpic.com/novel-pic/abc~tplv-shrink:1200:0.heic?x=1","current_play_position":5000,"vid_index":3,"vid":7698309376561400856,"episode_cnt":100,"duration":120000,"read_timestamp_ms":1798333270190},
		{"book_id_str":"111","is_delete":true,"vid":"222"},
		{"book_id_str":"","vid":"333"}
	],"has_more":false,"next_offset":0}}`))
	if err != nil {
		t.Fatal(err)
	}
	data, err := hgAccountCheckPayload(payload)
	if err != nil {
		t.Fatal(err)
	}
	items := hgParseHistoryRows(data)
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
	item := items[0]
	if item.SeriesID != "7698294694886788121" || item.EpisodeID != "7698309376561400856" ||
		item.VidIndex != 3 || item.Position != 5 || item.Duration != 120 || item.Episodes != 100 ||
		item.UpdatedAtMS != 1798333270190 {
		t.Errorf("item = %+v", item)
	}
	if !strings.HasPrefix(item.Cover, "https://p3-novel.byteimg.com/") || !strings.HasSuffix(item.Cover, ".webp") {
		t.Errorf("cover not converted: %s", item.Cover)
	}
}

func TestHGAccountParseFavoritesAndReservations(t *testing.T) {
	favorites := hgParseFavoriteRows(map[string]any{"video_shelf_info": []any{
		map[string]any{"series_title": "剧一", "collect_time": json.Number("1798000000"),
			"video_data": map[string]any{"series_id_str": "1001", "episode_cnt": json.Number("80"), "cover_url": "https://example.com/a.jpg"}},
		map[string]any{"video_data": map[string]any{"series_id_str": "1001"}},
		map[string]any{"series_id": "1002", "series_title": "剧二"},
	}})
	if len(favorites) != 2 || favorites[0].SeriesID != "1001" || favorites[0].CollectedAtMS != 1798000000000 {
		t.Errorf("favorites = %+v", favorites)
	}
	online := hgParseReservationRows(map[string]any{"subscribe_items": []any{
		map[string]any{"is_online": true, "item_id": "2001",
			"subscribe_data": map[string]any{"series_id": "2002", "title": "已上线剧", "episode_cnt": json.Number("60")}},
	}}, true)
	if len(online) != 1 || online[0].SeriesID != "2002" || online[0].Upcoming {
		t.Errorf("online reservations = %+v", online)
	}
	upcoming := hgParseReservationRows(map[string]any{"subscribe_items": []any{
		map[string]any{"is_online": false, "item_id": "3001", "expected_publish_time": json.Number("1798761600"),
			"subscribe_data": map[string]any{"title": "待上线剧"}},
	}}, false)
	if len(upcoming) != 1 || upcoming[0].SeriesID != "3001" || !upcoming[0].Upcoming || upcoming[0].Heat == "" {
		t.Errorf("upcoming reservations = %+v", upcoming)
	}
}

func TestHGAccountProgressBodies(t *testing.T) {
	progress, history := hgProgressBodies("7698294694886788121", "7698309376561400856", 2, 65000, 1798333270190)
	if !strings.Contains(string(progress), `"vid_index":3`) ||
		!strings.Contains(string(progress), `"current_play_time":65000`) {
		t.Errorf("progress body = %s", progress)
	}
	// book_id/vid 必须是数字而非字符串。
	if !strings.Contains(string(history), `"book_id":7698294694886788121`) ||
		!strings.Contains(string(history), `"vid":7698309376561400856`) ||
		strings.Contains(string(history), "@@") {
		t.Errorf("history body = %s", history)
	}
}

func TestHGAccountSessionRoundTrip(t *testing.T) {
	dir := t.TempDir()
	downloader := &Downloader{cfg: Config{dataDir: dir}}
	session := &hgAccountSession{
		Version: 1, Cookie: "sessionid=secret-value", LoginType: "phone",
		Device:  &hgAccountDevice{DeviceID: "123", IID: "456", CDID: "123e4567-e89b-42d3-a456-426614174000"},
		Profile: &hgAccountProfile{UID: "789", Name: "测试用户"},
	}
	hgAccountState.Lock()
	err := downloader.hgAccountSaveSessionLocked(session)
	hgAccountState.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, hgAccountSessionFile))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("session file mode = %o, want 600", info.Mode().Perm())
	}
	// 模拟重启：清内存后从文件恢复。
	hgAccountState.Lock()
	hgAccountState.loadedPath = ""
	hgAccountState.session = nil
	hgAccountState.Unlock()
	loaded := downloader.hgAccountCurrentSession()
	if loaded == nil || loaded.Profile == nil || loaded.Profile.Name != "测试用户" {
		t.Fatalf("loaded session = %+v", loaded)
	}
	// status 不得带出 cookie。
	encoded, _ := json.Marshal(loaded.status())
	if strings.Contains(string(encoded), "secret-value") || strings.Contains(string(encoded), "sessionid") {
		t.Errorf("status leaks cookie: %s", encoded)
	}
	downloader.hgAccountClearSession()
	if downloader.hgAccountCurrentSession() != nil {
		t.Error("session not cleared")
	}
	if _, err := os.Stat(filepath.Join(dir, hgAccountSessionFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("session file remains: %v", err)
	}
}

func TestHGAccountExpiredDetection(t *testing.T) {
	for _, raw := range []string{
		`{"code":100004,"message":"session_expired"}`,
		`{"code":0,"message":"session_expired","data":{}}`,
	} {
		payload, err := hgAccountDecodeJSON([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hgAccountCheckPayload(payload); !errors.Is(err, errHGSessionExpired) {
			t.Errorf("payload %s err = %v, want expired", raw, err)
		}
	}
	payload, _ := hgAccountDecodeJSON([]byte(`{"code":101144,"message":"追剧失败"}`))
	if _, err := hgAccountCheckPayload(payload); err == nil || errors.Is(err, errHGSessionExpired) {
		t.Errorf("business error misclassified: %v", err)
	}
}

// App 侧 Episode.id 是复合 ID「hongguo:<seriesID>:<vid>」，进度写回必须剥出 vid。
func TestHGAccountEpisodeVid(t *testing.T) {
	for input, want := range map[string]string{
		"hongguo:7600000000000000001:7600000000000000012": "7600000000000000012",
		"7600000000000000012":                             "7600000000000000012",
		" hongguo:1:42 ":                                  "42",
		"":                                                "",
		"hongguo:1:":                                      "",
		"hongguo:1:abc":                                   "",
		"0":                                               "",
	} {
		if got := hgEpisodeVid(input); got != want {
			t.Errorf("hgEpisodeVid(%q) = %q, want %q", input, got, want)
		}
	}
	chapters := []Chapter{
		{ID: "hongguo:100:9001"},
		{ID: "hongguo:100:9002"},
	}
	if got := hgVidFromChapters(chapters, 1); got != "9002" {
		t.Errorf("hgVidFromChapters index 1 = %q, want 9002", got)
	}
	for _, index := range []int{-1, 2} {
		if got := hgVidFromChapters(chapters, index); got != "" {
			t.Errorf("hgVidFromChapters index %d = %q, want empty", index, got)
		}
	}
}
