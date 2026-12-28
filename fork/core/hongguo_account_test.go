package core

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
