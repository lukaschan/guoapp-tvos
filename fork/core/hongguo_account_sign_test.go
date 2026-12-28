package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// Oracle 向量由 node 跑 GuoDuo（GPL-3.0）core/upstream/app-source.js 的
// 签名函数（buildMedusa/helios/xGorgon/branchOf，lines 52-155 原样抽取）生成：
// PROCESS_NONCE/PROCESS_STARTED 固定，Math.random 用预置队列，
// Date.now 固定为 khronos 秒。Go 侧同输入须字节一致。

var hgOldOracleDevice = &hgAccountDevice{
	DeviceID: "9876543210987654321",
	IID:      "1234567890123456789",
	CDID:     "123e4567-e89b-12d3-a456-426614174000",
}

func TestHGOldSignAccountReadOracle(t *testing.T) {
	params := hgOldSignParams{
		MessageRand: 1417339207, EnvLaunch: 109, EnvPID: 11101,
		Random: 2834678415, XMRand: 3307124817, HeliosRandom: 944892805,
		GorgonNonce: 7208, NowSeconds: 1767225600,
		ProcessNonce: "0123456789abcdefghij_-AB", ProcessStarted: 1767000000000,
	}
	values := [][2]string{
		{"offset", "0"}, {"limit", "50"}, {"is_online", "true"}, {"tab_type", "13"},
		{"session_id", ""}, {"subscribe_order_type", "0"}, {"swipe_type", "0"},
		{"need_calendar_schema", "false"}, {"subscribe_offset", "0"},
	}
	query, headers, err := hgOldSignAccountRead(
		hgAccountReadPairs(values, hgOldOracleDevice),
		hgAccountReadBase, "/reading/user/subscribe/list/v1/",
		hgOldOracleDevice, 1767225600123, params)
	if err != nil {
		t.Fatal(err)
	}
	wantQuery := "offset=0&limit=50&is_online=true&tab_type=13&session_id=&subscribe_order_type=0&swipe_type=0&need_calendar_schema=false&subscribe_offset=0&ac=wifi&channel=update_64&aid=8662&app_name=novelread&version_code=72232&version_name=7.2.2.32&device_platform=android&os=android&ssmix=a&device_type=25053RT47C&device_brand=Redmi&language=zh&os_api=36&os_version=16&manifest_version_code=72232&resolution=1280*2772&dpi=520&update_version_code=72232&host_abi=arm64-v8a&dragon_device_type=phone&pv_player=72232&compliance_status=0&need_personal_recommend=1&player_so_load=1&is_android_pad_screen=0&iid=1234567890123456789&device_id=9876543210987654321&cdid=123e4567-e89b-12d3-a456-426614174000&ts=1767225600&_rticket=1767225600127"
	if query != wantQuery {
		t.Fatalf("query mismatch:\n got %s\nwant %s", query, wantQuery)
	}
	if branch := hgOldBranchOf(query, nil, 1767225600); branch != 0 {
		t.Fatalf("branch = %d, want 0", branch)
	}
	want := map[string]string{
		"x-ss-req-ticket": "1767225600127",
		"x-khronos":       "1767225600",
		"x-ladon":         "aVW5AA==",
		"x-argus":         "ALlVaQ==",
		"x-gorgon":        "8404281c4001030aef80d32fe74002579a819c7b0665f7c04cc6",
		"x-helios":        "hetROPICVO4Z0tm5Xzs4NznIyokyZALCP5GMsQsmecbswOPj",
		"x-medusa":        "A7lVafdRCpPXbolS1pOdGVd2NHGPwgABbTVRvB7FAVGIOHref0PEbf0GEGSTyGZI6fUbxeP2PKpmCvUpEV64XM2sPMFfhVW6cJ4+KILrb03ilpnWc/U729TN0/7EPkuLSBB4a7lVHw2x4X8ICmhoxTfTONtFuespGYdrydEuihphbHqq75v7EPqCkjlFdMYeedM+9wdTtZgQrxB0hXZIrXlrT8QoHv1EizQgTFIx8oIu4ek70sEOJ2HC+gecz2TJEKlOLOQVVCvsRdNUR23hvOUvKfxkNN/UC+BemJV6APB7g27QUsHe5P4kqI/qTJp1MlEiHnjB0/2oHaRWshKUQ6Yx/tUzgjxU64+AEWAWy0fMxhFOh1iPYxkWFerlX3L5XCCb/IeDzWyzXjII6GLIarMhKOTh2mieZwrfxj0gGLD9EW3HePEVd3StThWAu2Ku6nK2zeV40OW/r5jk/gAkjpk4RbpMqOoJ68PMsJ83q4kiDzXfadMWHV0N4OL9pi1XCoM7IOgc+S9rolEVx+O/y6iC16uWbyR7O7aALPu4+bO1p3JDfkdJcOBBZk65ke+qNimX8EzMxUMBc2NyFazW8zDuTMOE4qmPptYDT5e/2PnyrcfqRu472i5d5/Omi7jWW8qgBU6UiPhOqE4VmCG3jVCX9WSvgGkkKxvU8SgZLnmMdU4PPd95GcJ/zA2nAQm4984ZeG06jmtP8EKn+L5y2j+KERN5S2KV4FNgBdwh7v2Cpqp9TIhbUxqlCmchWDBvSVThMDJ6LKqAg8CKld8X0G5CJNLDje/9V5OrTqofJIvz23+rDO0Z7CwMO9Wwc1IfEoazqajBUTJipYL7dN8/arh0KlKHkp6I3QcSDUNE4vPBFoblph7t9F7txSkf+hbmFLgJnfu4hG6FAfEShsUCl8RUrPNGnXZ/6X1wdD5VbS5u9RHIrbuxpMa4oa+nr5Bye4Cd5E0VCeULhD0OnGUoPbvm06lTuJdzPZOLkUA0JUOkpf/4V6X/+Rf1qA==",
	}
	for name, value := range want {
		if headers[name] != value {
			t.Errorf("header %s mismatch:\n got %s\nwant %s", name, headers[name], value)
		}
	}
}

func TestHGOldSignAccountWriteOracle(t *testing.T) {
	params := hgOldSignParams{
		MessageRand: 1460288880, EnvLaunch: 109, EnvPID: 11121,
		Random: 2877628088, XMRand: 3350074490, HeliosRandom: 987842478,
		GorgonNonce: 58327, ReadingRequest: 257698037, NowSeconds: 1767225600,
		ProcessNonce: "0123456789abcdefghij_-AB", ProcessStarted: 1767000000000,
	}
	body := []byte(`{"book_id_list":["7300000000000000001"],"is_cancelled":false,"modify_time":[1767225600456],"update_bookshelf_video_list":[{"book_id":"7300000000000000001","book_type":2,"group_name":"","modify_time":1767225600456,"video_shelf_operate_type":0}]}`)
	query, headers, err := hgOldSignAccountWrite(
		hgAccountWritePairs(hgOldOracleDevice),
		hgAccountWriteBase, "/reading/bookapi/bookshelf/video/update/v1/",
		body, hgOldOracleDevice, 1767225600456, params)
	if err != nil {
		t.Fatal(err)
	}
	wantQuery := "ac=wifi&aid=8662&app_name=novelread&channel=update_64&device_brand=Redmi&device_id=9876543210987654321&device_platform=android&device_type=25053RT47C&dpi=520&iid=1234567890123456789&language=zh&manifest_version_code=73532&os=android&os_api=36&os_version=16&resolution=1280*2772&ssmix=a&update_version_code=73532&version_code=73532&version_name=7.3.5.32&cdid=123e4567-e89b-12d3-a456-426614174000&compliance_status=0&ts=1767225600&_rticket=1767225600457"
	if query != wantQuery {
		t.Fatalf("query mismatch:\n got %s\nwant %s", query, wantQuery)
	}
	if branch := hgOldBranchOf(query, body, 1767225600); branch != 2 {
		t.Fatalf("branch = %d, want 2", branch)
	}
	want := map[string]string{
		"X-Reading-Request": "1767225600456-257698037",
		"X-Khronos":         "1767225600",
		"X-SS-Req-Ticket":   "1767225600457",
		"X-Helios":          "rkfhOvVzwOqxo/NV3+TSN323RQkC4AE/211IsnKx65f1S/7r",
		"X-Medusa":          "A7lVafdRCpPXbolS1pOdGVd2NHG4HgABsjU6FL7HAbCMOHpP6ccuaYbAGr3FIg7uH+S8/gzzHHbT5oAShIJkg7xMlFxNggjuaH1XRHyLF/P8yziUEhvYz+wPEWn8yUnz+k24HGAXa8jGzzt0Uy2ixxy+U30brkjiFWqni+mlSwfdBUyf5q+MIB3roNfCJpz6e4rJYdYIt7YUApHf+hStDqf4gMLmWP7+ZExLRc2hO+8ld+R+WL80/kzL9aG0g/WZFppmbAytf09lewVGk3oqSbZmItAQQDeGoCtFGy095/CrBRWHkQxWsLLGBCp5MPFlHZzH9kxM8Hqir/vTFOBk7/LhIFQQ+CjLUfwBR/Owli3fbZxzDmQ4VY7i3gOJEEXiMJzF6fBtIjZPjyHSP+VAeITqtqv7Bml8TqmMPA/gixHiXbsTohCHY3eXONK6tMGtqgn8cjj7bsUnZbEpXYckvzfkhBgaSxKhtQ/yG5q/PZ0VxHccw66+MP9EqcrneXirveFg3kZ9+St6daGKWTXtrCCDP17H3QcjzBM1ouAs7QIJJl219D6hm+YPeQ+UnA1FsoqhEVv08H3iKAnpLcOCMxFlGaK4wXP73ss3AAeVxjLNq1PyRIEdNfZ0EtME3Tf1UpkZHeW+nRCLJQRB8jnyaCt79saZkGBjORjjh4QxZNSIcisjcSJ1qUpZqAq1NT0K1yhpaV8B2gPbah0Tunt/Grcaui7qRdrNIRNMgv4+zcofaKLXG6Pm4Dtab0Oz67KlboGMBqdrdmCbOfzADeq9saZzzT8Z/QnFcZA/zZR5vpqCAVSJVK/8WmuUHE+rn015r3x6DmrL4l4xUFGk9TdWMHh5+wpsnpYxs5u5OqlnYEHt1BG68wLrZ0XDLP4g3w/idtxDj6f31c6wMOJLNyYjAJiYqeMvYYvD/Iyt14q+H6PxwXRR/omInuEvlWfnoU++o/5JE6xuWMHmGRsJaMZctLSd6PtTEb9lSNjbq08FVEgf1f/719X/+peFqw==",
		"X-Gorgon":          "8404d7e3400116e2be0dd96d30d89ffabe51c2857cf8518210ca",
		"X-SS-STUB":         "F834D5AFE507BFCAACCC80BA3DA83D18",
	}
	for name, value := range want {
		if headers[name] != value {
			t.Errorf("header %s mismatch:\n got %s\nwant %s", name, headers[name], value)
		}
	}
	if _, ok := headers["X-Argus"]; ok {
		t.Error("write headers must not contain X-Argus")
	}
	if _, ok := headers["X-Ladon"]; ok {
		t.Error("write headers must not contain X-Ladon")
	}
}

func TestHGAccountDecodeDiag(t *testing.T) {
	_, err := hgAccountDecodeJSONDiag([]byte("<html>blocked</html>"), 200, "text/html; charset=utf-8")
	if err == nil || !strings.Contains(err.Error(), "HTTP 200") ||
		!strings.Contains(err.Error(), "20 字节") || !strings.Contains(err.Error(), "text/html") {
		t.Fatalf("diag error = %v", err)
	}
	if _, err := hgAccountDecodeJSONDiag([]byte(`{"code":0} trailing`), 200, "application/json"); err == nil {
		t.Fatal("trailing data should fail")
	}
	if _, err := hgAccountDecodeJSONDiag([]byte(`{"code":0}`), 200, "application/json"); err != nil {
		t.Fatalf("valid json: %v", err)
	}
}

type hgAccountRoundTripFunc func(*http.Request) (*http.Response, error)

func (f hgAccountRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func hgAccountTestResponse(status int, contentType, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestHGAccountDoTooLarge(t *testing.T) {
	downloader := &Downloader{client: &http.Client{Transport: hgAccountRoundTripFunc(
		func(r *http.Request) (*http.Response, error) {
			return hgAccountTestResponse(200, "application/json", strings.Repeat("x", hgAccountMaxBody+1)), nil
		})}}
	request, _ := http.NewRequest(http.MethodGet, "https://example.invalid/", nil)
	_, _, _, err := downloader.hgAccountDo(context.Background(), request, 0)
	if !errors.Is(err, errHGAccountTooLarge) {
		t.Fatalf("err = %v, want errHGAccountTooLarge", err)
	}
}

func TestHGAccountReservationsPartial(t *testing.T) {
	downloader := &Downloader{client: &http.Client{Transport: hgAccountRoundTripFunc(
		func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.RawQuery, "is_online=true") {
				return hgAccountTestResponse(200, "application/octet-stream", "\x00\x01binary"), nil
			}
			return hgAccountTestResponse(200, "application/json",
				`{"code":0,"data":{"subscribe_items":[{"item_id":"7300000000000000002","is_online":false,"subscribe_data":{"title":"待上线剧","cover":"","episode_cnt":0}}]}}`), nil
		})}}
	session := &hgAccountSession{Cookie: "sessionid=test", Device: hgOldOracleDevice}
	items, partial, err := downloader.hgAccountReservations(context.Background(), session)
	if err != nil {
		t.Fatal(err)
	}
	if !partial || len(items) != 1 || items[0].Title != "待上线剧" || !items[0].Upcoming {
		t.Fatalf("items=%+v partial=%v", items, partial)
	}
}
