package core

// 红果账号登录与云端同步（观看历史/收藏/预约读取，收藏/进度写回）。
// 接口与请求格式照 GuoDuo（GPL-3.0）core/phone-login.cjs、core/account-feed.cjs、
// core/upstream/account-session.js、core/upstream/app-source.js 的 signedAccountRequest 移植。
// 会话 cookie 只存核心 dataDir 的 session 文件，永不返回给 UI 层；
// 手机号/验证码不落盘、不打日志。

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/rc4"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	hgAccountSessionFile = "hongguo-account-session.json"
	hgAccountReadBase    = "https://api5-normal-sinfonlinea.fqnovel.com"
	hgAccountWriteBase   = "https://api5-normal-sinfonlineb.fqnovel.com"
	hgPassportBase       = "https://api5-normal-lq.fqnovel.com"
	hgWebBase            = "https://hongguoduanju.com"
	hgAccountReadUA      = "com.phoenix.read/72232 (Linux; U; Android 16; zh_CN; 25053RT47C; Build/BP2A.250605.031.A3)"
	hgAccountWriteUA     = "com.phoenix.read/73532 (Linux; U; Android 16; zh_CN; 25053RT47C; Build/BP2A.250605.031.A3; Cronet/TTNetVersion:04657795 2026-01-23 QuicVersion:c67e9834 2025-09-08)"
	hgWebUA              = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36"
)

var errHGSessionExpired = errors.New("登录已失效，请重新登录")

type hgAccountInput struct {
	Phone      string `json:"phone"`
	Code       string `json:"code"`
	LoginID    string `json:"loginId"`
	SeriesID   string `json:"seriesId"`
	Add        bool   `json:"add"`
	EpisodeID  string `json:"episodeId"`
	Index      int    `json:"index"`
	PositionMS int64  `json:"positionMs"`
}

type hgAccountDevice struct {
	DeviceID string `json:"deviceId"`
	IID      string `json:"iid"`
	CDID     string `json:"cdid"`
	OpenUDID string `json:"openudid,omitempty"`
}

func (device *hgAccountDevice) valid() bool {
	return device != nil && hgNumericID(device.DeviceID) && hgNumericID(device.IID) &&
		len(device.CDID) == 36
}

type hgAccountProfile struct {
	UID    string `json:"uid"`
	Name   string `json:"name"`
	Avatar string `json:"avatar"`
	VIP    bool   `json:"vip"`
}

type hgAccountSession struct {
	Version   int               `json:"version"`
	Cookie    string            `json:"cookie"`
	LoginType string            `json:"loginType"`
	Device    *hgAccountDevice  `json:"device,omitempty"`
	Profile   *hgAccountProfile `json:"profile,omitempty"`
}

type hgAccountStatus struct {
	LoggedIn bool   `json:"loggedIn"`
	Expired  bool   `json:"expired,omitempty"`
	UID      string `json:"uid,omitempty"`
	Name     string `json:"name,omitempty"`
	Avatar   string `json:"avatar,omitempty"`
	VIP      bool   `json:"vip,omitempty"`
}

func (session *hgAccountSession) status() hgAccountStatus {
	if session == nil || session.Cookie == "" {
		return hgAccountStatus{}
	}
	status := hgAccountStatus{LoggedIn: true}
	if session.Profile != nil {
		status.UID = session.Profile.UID
		status.Name = session.Profile.Name
		status.Avatar = session.Profile.Avatar
		status.VIP = session.Profile.VIP
	}
	if status.Name == "" {
		status.Name = "红果用户"
	}
	return status
}

type hgPhoneLoginState struct {
	mu      sync.Mutex
	device  *hgAccountDevice
	cookies map[string]string
	token   string
	phone   string
	code    string
	mfa     *hgPhoneMFA
}

type hgPhoneMFA struct {
	encryptUID string
	codeKey    string
	logID      string
	number     string
	content    string
}

type hgQRLoginState struct {
	id        string
	token     string
	cookies   map[string]string
	expiresAt time.Time
}

var hgAccountState struct {
	sync.Mutex
	loadedPath string
	session    *hgAccountSession
	phone      *hgPhoneLoginState
	qr         *hgQRLoginState
	verifying  bool
}

func hgNumericID(value string) bool {
	if len(value) == 0 || len(value) > 30 {
		return false
	}
	nonZero := false
	for _, c := range value {
		if c < '0' || c > '9' {
			return false
		}
		if c != '0' {
			nonZero = true
		}
	}
	return nonZero
}

// hgEpisodeVid 从分集 ID 取红果 vid：App 侧 Episode.id 是复合 ID
// 「hongguo:<seriesID>:<vid>」，也兼容纯数字 vid；取最后一段并校验。
func hgEpisodeVid(episodeID string) string {
	text := strings.TrimSpace(episodeID)
	if index := strings.LastIndex(text, ":"); index >= 0 {
		text = text[index+1:]
	}
	if hgNumericID(text) {
		return text
	}
	return ""
}

// hgVidFromChapters 按 0 基集号下标从详情分集表取 vid（存量进度补报时
// 本地历史没存 vid，靠 seriesId+index 解析）。
func hgVidFromChapters(chapters []Chapter, index int) string {
	if index < 0 || index >= len(chapters) {
		return ""
	}
	return hgEpisodeVid(chapters[index].ID)
}

func hgAccountIDOf(value any) string {
	text := strings.TrimSpace(hgAccountString(value))
	if hgNumericID(text) {
		return text
	}
	return ""
}

func hgAccountString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case json.Number:
		return typed.String()
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(typed)
	default:
		return fmt.Sprint(typed)
	}
}

func hgAccountNumber(value any) float64 {
	switch typed := value.(type) {
	case json.Number:
		number, _ := typed.Float64()
		return number
	case float64:
		return typed
	case string:
		number, _ := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return number
	default:
		return 0
	}
}

func hgAccountMap(value any) map[string]any {
	if typed, ok := value.(map[string]any); ok {
		return typed
	}
	return nil
}

func hgAccountList(value any) []any {
	if typed, ok := value.([]any); ok {
		return typed
	}
	return nil
}

var hgAccountTagPattern = regexp.MustCompile(`<[^>]*>`)
var hgAccountSpacePattern = regexp.MustCompile(`\s+`)
var hgAccountLongDigitPattern = regexp.MustCompile(`[0-9]{7,}`)

func hgAccountCleanText(value any) string {
	text := hgAccountTagPattern.ReplaceAllString(hgAccountString(value), "")
	replacer := strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", "\"", "&#39;", "'")
	text = hgAccountSpacePattern.ReplaceAllString(replacer.Replace(text), " ")
	return strings.TrimSpace(text)
}

func hgAccountCover(value any) string {
	text := strings.TrimSpace(hgAccountString(value))
	if strings.HasPrefix(text, "//") {
		text = "https:" + text
	}
	if !strings.HasPrefix(text, "http://") && !strings.HasPrefix(text, "https://") {
		return ""
	}
	if parsed, err := url.Parse(text); err == nil &&
		strings.HasSuffix(strings.ToLower(parsed.Path), ".heic") &&
		strings.HasSuffix(parsed.Hostname(), "-reading-sign.fqnovelpic.com") {
		source := strings.Split(parsed.Path, "~tplv-")[0]
		return "https://p3-novel.byteimg.com" + source + "~tplv-shrink:320:0.webp"
	}
	return text
}

func hgAccountMillis(value any) int64 {
	number := int64(hgAccountNumber(value))
	if number > 0 && number < 10_000_000_000 {
		return number * 1000
	}
	return number
}

func (downloader *Downloader) hgAccountSessionPath() string {
	if downloader.cfg.dataDir == "" {
		return ""
	}
	return filepath.Join(downloader.cfg.dataDir, hgAccountSessionFile)
}

// loadSessionLocked 读 session 文件；调用方须持有 hgAccountState 锁。
func (downloader *Downloader) hgAccountLoadSessionLocked() *hgAccountSession {
	path := downloader.hgAccountSessionPath()
	if hgAccountState.loadedPath == path {
		return hgAccountState.session
	}
	hgAccountState.loadedPath = path
	hgAccountState.session = nil
	if path == "" {
		return nil
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var session hgAccountSession
	if json.Unmarshal(content, &session) != nil || session.Version != 1 || session.Cookie == "" {
		return nil
	}
	hgAccountState.session = &session
	return hgAccountState.session
}

func (downloader *Downloader) hgAccountSaveSessionLocked(session *hgAccountSession) error {
	hgAccountState.session = session
	hgAccountState.loadedPath = downloader.hgAccountSessionPath()
	path := hgAccountState.loadedPath
	if path == "" {
		return errors.New("本地存储不可用，登录状态无法保存")
	}
	if session == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(session)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return nativeDownloadWrite(path, data)
}

func (downloader *Downloader) hgAccountClearSession() {
	hgAccountState.Lock()
	defer hgAccountState.Unlock()
	_ = downloader.hgAccountSaveSessionLocked(nil)
}

func (downloader *Downloader) hgAccountCurrentSession() *hgAccountSession {
	hgAccountState.Lock()
	defer hgAccountState.Unlock()
	return downloader.hgAccountLoadSessionLocked()
}

// hgAccountDo 发请求且不跟随重定向（扫码登录要手动收 cookie），读完并关体。
func (downloader *Downloader) hgAccountDo(ctx context.Context, request *http.Request, timeout time.Duration) (int, http.Header, []byte, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
		request = request.WithContext(ctx)
	}
	var release func()
	if downloader.limiter != nil {
		var err error
		release, err = downloader.limiter.acquire(request.Context(), request)
		if err != nil {
			return 0, nil, nil, err
		}
		defer release()
	}
	client := downloader.client
	if client == nil {
		client = http.DefaultClient
	}
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	response, err := noRedirect.Do(request)
	if err != nil {
		return 0, nil, nil, err
	}
	defer response.Body.Close()
	// 上限 8MB 且超限明确报错：旧的 2MB LimitReader 会静默截断大响应，
	// 截断后的 JSON 解码失败只报「返回异常」，掩盖真实原因。
	body, err := io.ReadAll(io.LimitReader(response.Body, hgAccountMaxBody+1))
	if err != nil {
		return response.StatusCode, response.Header, nil, err
	}
	if len(body) > hgAccountMaxBody {
		return response.StatusCode, response.Header, nil,
			fmt.Errorf("%w（HTTP %d，超过 %d 字节）", errHGAccountTooLarge, response.StatusCode, hgAccountMaxBody)
	}
	return response.StatusCode, response.Header, body, nil
}

const hgAccountMaxBody = 8 << 20

var errHGAccountTooLarge = errors.New("红果账号服务响应过大")

func hgAccountDecodeJSON(body []byte) (map[string]any, error) {
	return hgAccountDecodeJSONDiag(body, 0, "")
}

// hgAccountDecodeJSONDiag 解码失败时带诊断（HTTP 状态、体长、Content-Type），
// 不含响应内容与 cookie，方便真机定位非 JSON 响应。
func hgAccountDecodeJSONDiag(body []byte, status int, contentType string) (map[string]any, error) {
	var payload map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	err := decoder.Decode(&payload)
	if err == nil && payload != nil {
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			err = errors.New("trailing data")
		}
	}
	if err != nil || payload == nil {
		ct := strings.TrimSpace(contentType)
		if ct == "" {
			ct = "无 Content-Type"
		}
		if len(ct) > 64 {
			ct = ct[:64]
		}
		return nil, fmt.Errorf("红果账号服务返回异常（HTTP %d，%d 字节，%s）", status, len(body), ct)
	}
	return payload, nil
}

func hgCookieHeader(cookies map[string]string) string {
	names := make([]string, 0, len(cookies))
	for name, value := range cookies {
		if name != "" && value != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, name+"="+cookies[name])
	}
	return strings.Join(parts, "; ")
}

func hgCookieParse(header string) map[string]string {
	cookies := map[string]string{}
	for _, part := range strings.Split(header, ";") {
		name, value, found := strings.Cut(strings.TrimSpace(part), "=")
		if found && name != "" {
			cookies[name] = value
		}
	}
	return cookies
}

func hgCookieAbsorb(cookies map[string]string, header http.Header) {
	for _, line := range header.Values("Set-Cookie") {
		pair, _, _ := strings.Cut(line, ";")
		name, value, found := strings.Cut(strings.TrimSpace(pair), "=")
		if found && name != "" {
			cookies[name] = value
		}
	}
}

// hgRegisterAccountDevice 新注册一台匿名设备（照 GuoDuo playback-device.js 的 Redmi 画像）。
// 手机号登录每次用新设备并把身份随 session 保存；扫码登录用它做账号读请求的匿名身份。
func (downloader *Downloader) hgRegisterAccountDevice(ctx context.Context) (*hgAccountDevice, error) {
	cdid := uuidLike()
	openUDID := randomHex(8)
	now := time.Now().UnixMilli()
	header := map[string]any{
		"display_name": "红果免费短剧", "update_version_code": 73932, "manifest_version_code": 73932,
		"app_version_minor": "7.3.9.32", "aid": 8662, "channel": "update_64", "package": "com.phoenix.read",
		"app_version": "7.3.9.32", "version_code": 73932, "sdk_version": "3.7.0-rc.34-fanqie-xiaoshuo",
		"sdk_target_version": 29, "git_hash": "3a88f4e", "os": "Android", "os_version": "16", "os_api": 36,
		"device_model": "25053RT47C", "device_brand": "Redmi", "device_manufacturer": "Redmi",
		"cpu_abi": "arm64-v8a", "release_build": "b5e187f", "density_dpi": 520, "display_density": "mdpi",
		"resolution": "1280x2772", "language": "zh", "timezone": 8, "access": "wifi", "not_request_sender": 0,
		"carrier": "CHINA MOBILE", "mcc_mnc": "46000", "rom": "eng.root.20231116.160340",
		"rom_version": "W528JS release-keys", "cdid": cdid,
		"sig_hash": "56a962410c494bbaf0b58dba20cae56f", "openudid": openUDID,
		"clientudid": uuidLike(), "ipv6_list": []any{}, "region": "CN", "tz_name": "Asia/Shanghai",
		"tz_offset": 28800, "sim_region": "cn", "sim_serial_number": []any{}, "oaid_may_support": false,
		"req_id": uuidLike(), "device_platform": "android",
		"custom":                map[string]any{"account_region_src": "fallback", "account_region": "cn", "host_bit": 64, "dragon_device_type": "phone"},
		"pre_installed_channel": "", "apk_first_install_time": now, "is_system_app": 0,
		"sdk_flavor": "china", "guest_mode": 0,
	}
	payload, err := json.Marshal(map[string]any{"magic_tag": "ss_app_log", "header": header, "_gen_time": now})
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
	stub := md5.Sum(body)
	var lastErr error
	for _, base := range hongguoLVRegisterHosts {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost,
			base+"/service/2/device_register/?tt_data=a&cronet_version=8d40f833_2026-03-03&ttnet_version=4.2.243.31-douyin&use_store_region_cookie=1",
			bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		request.Header.Set("User-Agent", "com.phoenix.read/72232 (Linux; U; Android 16; zh_CN; 25053RT47C; Build/BP2A.250605.031.A3)")
		request.Header.Set("Accept", "application/json")
		request.Header.Set("Content-Type", "application/octet-stream;tt-data=a")
		request.Header.Set("Log-Encode-Type", "gzip")
		request.Header.Set("X-SS-DP", "8662")
		request.Header.Set("X-SS-Req-Ticket", strconv.FormatInt(now, 10))
		request.Header.Set("X-Vc-Bdturing-Sdk-Version", "4.0.3.cn")
		request.Header.Set("Lc", "101")
		request.Header.Set("Sdk-Version", "2")
		request.Header.Set("Passport-Sdk-Version", "5051452")
		request.Header.Set("X-Neptune", "-8|50:51:59:30:40:47:49:39")
		request.Header.Set("X-SS-STUB", strings.ToUpper(hex.EncodeToString(stub[:])))
		status, _, content, err := downloader.hgAccountDo(ctx, request, 10*time.Second)
		if err != nil {
			lastErr = err
			continue
		}
		if status != http.StatusOK {
			lastErr = fmt.Errorf("红果设备注册 HTTP %d", status)
			continue
		}
		parsed, err := hgAccountDecodeJSON(content)
		if err != nil {
			lastErr = err
			continue
		}
		deviceID := hongguoGDResponseID(parsed, "device_id")
		installID := hongguoGDResponseID(parsed, "install_id")
		if deviceID == "" || installID == "" {
			lastErr = errors.New("红果设备注册未返回设备标识")
			continue
		}
		return &hgAccountDevice{DeviceID: deviceID, IID: installID, CDID: cdid, OpenUDID: openUDID}, nil
	}
	if lastErr == nil {
		lastErr = errors.New("红果设备注册失败，请检查网络后重试")
	}
	return nil, lastErr
}

// hgAccountEnsureDevice 保证 session 有可用的账号设备身份，缺了就新注册并落盘。
func (downloader *Downloader) hgAccountEnsureDevice(ctx context.Context, session *hgAccountSession) (*hgAccountDevice, error) {
	if session.Device.valid() {
		return session.Device, nil
	}
	device, err := downloader.hgRegisterAccountDevice(ctx)
	if err != nil {
		return nil, err
	}
	hgAccountState.Lock()
	defer hgAccountState.Unlock()
	current := downloader.hgAccountLoadSessionLocked()
	if current == session {
		session.Device = device
		_ = downloader.hgAccountSaveSessionLocked(session)
	}
	return device, nil
}

func hgAccountReadPairs(values [][2]string, device *hgAccountDevice) [][2]string {
	pairs := append([][2]string{}, values...)
	pairs = append(pairs,
		[2]string{"ac", "wifi"}, [2]string{"channel", "update_64"}, [2]string{"aid", "8662"},
		[2]string{"app_name", "novelread"}, [2]string{"version_code", "72232"},
		[2]string{"version_name", "7.2.2.32"}, [2]string{"device_platform", "android"},
		[2]string{"os", "android"}, [2]string{"ssmix", "a"}, [2]string{"device_type", "25053RT47C"},
		[2]string{"device_brand", "Redmi"}, [2]string{"language", "zh"}, [2]string{"os_api", "36"},
		[2]string{"os_version", "16"}, [2]string{"manifest_version_code", "72232"},
		[2]string{"resolution", "1280*2772"}, [2]string{"dpi", "520"},
		[2]string{"update_version_code", "72232"}, [2]string{"host_abi", "arm64-v8a"},
		[2]string{"dragon_device_type", "phone"}, [2]string{"pv_player", "72232"},
		[2]string{"compliance_status", "0"}, [2]string{"need_personal_recommend", "1"},
		[2]string{"player_so_load", "1"}, [2]string{"is_android_pad_screen", "0"},
		[2]string{"iid", device.IID}, [2]string{"device_id", device.DeviceID},
		[2]string{"cdid", device.CDID},
	)
	return pairs
}

// hgAccountGet 带登录 cookie 的账号读接口（旧方言分支 0 签名，照 GuoDuo
// signedAccountRequest；新方言签名预约接口不接受，见 hongguo_account_sign.go）。
func (downloader *Downloader) hgAccountGet(ctx context.Context, session *hgAccountSession, apiPath string, values [][2]string) (map[string]any, error) {
	device, err := downloader.hgAccountEnsureDevice(ctx, session)
	if err != nil {
		return nil, err
	}
	query, headers, err := hgOldSignAccountRead(hgAccountReadPairs(values, device),
		hgAccountReadBase, apiPath, device, time.Now().UnixMilli(), hgOldRandomParams())
	if err != nil {
		return nil, errors.New("账号请求签名失败，请重试")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, hgAccountReadBase+apiPath+"?"+query, nil)
	if err != nil {
		return nil, err
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	request.Header.Set("Cookie", session.Cookie)
	status, responseHeader, body, err := downloader.hgAccountDo(ctx, request, 15*time.Second)
	if err != nil {
		if errors.Is(err, errHGAccountTooLarge) {
			return nil, err
		}
		return nil, errors.New("红果账号服务连接失败，请稍后重试")
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("红果账号服务暂不可用（%d）", status)
	}
	payload, err := hgAccountDecodeJSONDiag(body, status, responseHeader.Get("Content-Type"))
	if err != nil {
		return nil, err
	}
	return hgAccountCheckPayload(payload)
}

func hgAccountCheckPayload(payload map[string]any) (map[string]any, error) {
	code := int64(hgAccountNumber(payload["code"]))
	if payload["code"] == nil {
		code = int64(hgAccountNumber(payload["Code"]))
	}
	message := hgAccountString(payload["message"])
	data := hgAccountMap(payload["data"])
	name := ""
	if data != nil {
		name = hgAccountString(data["name"]) + hgAccountString(data["error_name"])
	}
	if code == 100004 || strings.Contains(strings.ToLower(message), "session_expired") ||
		strings.Contains(strings.ToLower(name), "session_expired") {
		return nil, errHGSessionExpired
	}
	if code != 0 {
		return nil, fmt.Errorf("红果账号接口未完成（%d）", code)
	}
	if data == nil {
		return map[string]any{}, nil
	}
	return data, nil
}

// hgAccountFetchProfile 读账号资料；uid 为空视为登录失效。
func (downloader *Downloader) hgAccountFetchProfile(ctx context.Context, session *hgAccountSession) (*hgAccountProfile, error) {
	data, err := downloader.hgAccountGet(ctx, session, "/reading/user/info/v1/", nil)
	if err != nil {
		return nil, err
	}
	uid := hgAccountIDOf(data["biz_user_id"])
	if uid == "" {
		uid = hgAccountIDOf(data["user_id"])
	}
	if uid == "" {
		return nil, errHGSessionExpired
	}
	profile := &hgAccountProfile{
		UID:    uid,
		Name:   hgAccountCleanText(data["user_name"]),
		Avatar: hgAccountCover(data["expand_avatar_url"]),
	}
	if profile.Name == "" {
		profile.Name = "红果用户"
	}
	if profile.Avatar == "" {
		profile.Avatar = hgAccountCover(data["avatar_url"])
	}
	if vip := hgAccountMap(data["vip_info"]); vip != nil {
		profile.VIP = hgAccountString(vip["is_vip"]) == "1"
	}
	return profile, nil
}

// hgAccountWebJSON 官网 passport 接口（扫码登录/保活），cookie jar 进出。
func (downloader *Downloader) hgAccountWebJSON(ctx context.Context, apiPath string, params url.Values, cookies map[string]string) (map[string]any, error) {
	query := url.Values{
		"aid": {"513755"}, "passport_jssdk_version": {"3.4.10"}, "passport_jssdk_type": {"normal"},
		"account_sdk_source": {"web"}, "is_from_ttaccountsdk": {"1"}, "language": {"zh"},
	}
	for name, values := range params {
		query[name] = values
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, hgWebBase+apiPath+"?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", hgWebUA)
	request.Header.Set("Referer", hgWebBase+"/")
	request.Header.Set("Origin", hgWebBase)
	request.Header.Set("Accept", "application/json, text/javascript")
	if header := hgCookieHeader(cookies); header != "" {
		request.Header.Set("Cookie", header)
	}
	status, responseHeader, body, err := downloader.hgAccountDo(ctx, request, 15*time.Second)
	if err != nil {
		return nil, errors.New("红果网页登录连接失败，请稍后重试")
	}
	hgCookieAbsorb(cookies, responseHeader)
	if status != http.StatusOK {
		return nil, fmt.Errorf("红果网页登录请求失败（HTTP %d）", status)
	}
	payload, err := hgAccountDecodeJSON(body)
	if err != nil {
		return nil, errors.New("红果网页登录响应异常")
	}
	return payload, nil
}

func hgAccountWebData(payload map[string]any) (map[string]any, error) {
	message := hgAccountString(payload["message"])
	if message != "" && !strings.EqualFold(message, "success") {
		data := hgAccountMap(payload["data"])
		description := ""
		if data != nil {
			description = hgAccountCleanText(data["description"])
		}
		if description == "" {
			description = hgAccountCleanText(message)
		}
		return nil, errors.New(hgAccountLongDigitPattern.ReplaceAllString(description, "***"))
	}
	if payload["code"] != nil && int64(hgAccountNumber(payload["code"])) != 0 {
		return nil, fmt.Errorf("红果账号接口返回错误（%d）", int64(hgAccountNumber(payload["code"])))
	}
	data := hgAccountMap(payload["data"])
	if data == nil {
		return nil, errors.New("红果账号接口返回内容为空")
	}
	return data, nil
}

// hgAccountKeepAlive 官网保活：明确过期才返回 expired，网络抖动不动；
// 服务端回写的新 cookie 合并保存。照 GuoDuo account-feed.cjs keepAlive。
func (downloader *Downloader) hgAccountKeepAlive(ctx context.Context, session *hgAccountSession) (expired bool) {
	cookies := hgCookieParse(session.Cookie)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		hgWebBase+"/passport/account/info/v2/?aid=513755&account_sdk_source=web", nil)
	if err != nil {
		return false
	}
	request.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15")
	request.Header.Set("Referer", hgWebBase+"/")
	request.Header.Set("Origin", hgWebBase)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Cookie", session.Cookie)
	status, responseHeader, body, err := downloader.hgAccountDo(ctx, request, 10*time.Second)
	if err != nil {
		return false
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return true
	}
	payload, err := hgAccountDecodeJSON(body)
	if err != nil {
		return false
	}
	data := hgAccountMap(payload["data"])
	if data == nil {
		return false
	}
	if int64(hgAccountNumber(data["error_code"])) == 13 ||
		strings.Contains(hgAccountString(data["description"]), "会话过期") ||
		strings.Contains(strings.ToLower(hgAccountString(payload["message"])), "session_expired") {
		return true
	}
	if hgAccountIDOf(data["user_id_str"]) == "" && hgAccountIDOf(data["user_id"]) == "" {
		return false
	}
	hgCookieAbsorb(cookies, responseHeader)
	merged := hgCookieHeader(cookies)
	if merged != "" && merged != session.Cookie {
		hgAccountState.Lock()
		if downloader.hgAccountLoadSessionLocked() == session {
			session.Cookie = merged
			_ = downloader.hgAccountSaveSessionLocked(session)
		}
		hgAccountState.Unlock()
	}
	return false
}

// hgAccountVerifyAndSave 登录成功后验证资料并保存 session。
func (downloader *Downloader) hgAccountVerifyAndSave(ctx context.Context, cookie, loginType string, device *hgAccountDevice) (hgAccountStatus, error) {
	session := &hgAccountSession{Version: 1, Cookie: cookie, LoginType: loginType, Device: device}
	profile, err := downloader.hgAccountFetchProfile(ctx, session)
	if err != nil {
		return hgAccountStatus{}, err
	}
	session.Profile = profile
	hgAccountState.Lock()
	defer hgAccountState.Unlock()
	if err := downloader.hgAccountSaveSessionLocked(session); err != nil {
		return hgAccountStatus{}, err
	}
	return session.status(), nil
}

// ── 手机号 + 验证码登录（照 GuoDuo phone-login.cjs + 非 +86 协议对齐）──

type hgPhoneCountry struct {
	Code string
	Name string
	Min  int
	Max  int
}

// 红果官方登录页支持的 14 个国家/地区（默认中国大陆 +86，长度与分组规则对齐官方）。
var hgPhoneCountries = []hgPhoneCountry{
	{Code: "+86", Name: "中国大陆", Min: 11, Max: 11},
	{Code: "+852", Name: "中国香港", Min: 8, Max: 8},
	{Code: "+853", Name: "中国澳门", Min: 8, Max: 8},
	{Code: "+886", Name: "中国台湾", Min: 9, Max: 10},
	{Code: "+60", Name: "马来西亚", Min: 9, Max: 10},
	{Code: "+65", Name: "新加坡", Min: 8, Max: 8},
	{Code: "+62", Name: "印度尼西亚", Min: 10, Max: 13},
	{Code: "+95", Name: "缅甸", Min: 9, Max: 10},
	{Code: "+63", Name: "菲律宾", Min: 7, Max: 10},
	{Code: "+84", Name: "越南", Min: 9, Max: 10},
	{Code: "+855", Name: "柬埔寨", Min: 8, Max: 9},
	{Code: "+81", Name: "日本", Min: 9, Max: 11},
	{Code: "+82", Name: "韩国", Min: 8, Max: 11},
	{Code: "+971", Name: "阿联酋", Min: 9, Max: 9},
}

func hgValidCNLocal(local string) bool {
	return len(local) == 11 && local[0] == '1' && local[1] >= '3' && local[1] <= '9'
}

func hgPhoneDigits(raw string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, raw)
}

func hgNormalizeCNPhone(raw string) string {
	digits := hgPhoneDigits(raw)
	if strings.HasPrefix(digits, "86") && len(digits) == 13 {
		digits = digits[2:]
	}
	if hgValidCNLocal(digits) {
		return "+86" + digits
	}
	return ""
}

func hgPhoneCountryByPrefix(canonical string) (hgPhoneCountry, bool) {
	var best hgPhoneCountry
	for _, country := range hgPhoneCountries {
		if strings.HasPrefix(canonical, country.Code) && len(country.Code) > len(best.Code) {
			best = country
		}
	}
	return best, best.Code != ""
}

// hgNormalizePhone 归一手机号为紧凑 E.164（不带 + 按中国大陆 11 位处理，保持向后兼容；
// 带 + 按国家/地区区号校验，非 +86 保留本地号前导零以与官方红果 App 一致）。
func hgNormalizePhone(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "+") {
		if phone := hgNormalizeCNPhone(trimmed); phone != "" {
			return phone, nil
		}
		return "", errors.New("请输入正确的 11 位手机号")
	}
	digits := hgPhoneDigits(trimmed)
	if len(digits) == 0 || digits[0] < '1' || digits[0] > '9' {
		return "", errors.New("请输入正确的手机号")
	}
	canonical := "+" + digits
	if country, ok := hgPhoneCountryByPrefix(canonical); ok {
		local := strings.TrimPrefix(canonical, country.Code)
		if country.Code == "+86" {
			if hgValidCNLocal(local) {
				return canonical, nil
			}
			return "", errors.New("请输入正确的 11 位手机号")
		}
		if len(local) < country.Min || len(local) > country.Max || len(digits) > 15 {
			return "", fmt.Errorf("请输入正确的%s手机号", country.Name)
		}
		return canonical, nil
	}
	// 自定义其他国际区号（如 +1 / +44 / +61）：按 E.164 长度范围校验。
	if len(digits) < 7 || len(digits) > 15 {
		return "", errors.New("请输入正确的手机号")
	}
	return canonical, nil
}

// hgPassportWirePhone 构造发往 Passport 的 mobile 原文（随后再经 xor5）：
// +86 保持紧凑；已知非 +86 地区按最大长度做空格分组（如 +8526123 4567、+81090 1234 5678）。
func hgPassportWirePhone(canonical string) string {
	if strings.HasPrefix(canonical, "+86") {
		return canonical
	}
	country, ok := hgPhoneCountryByPrefix(canonical)
	if !ok {
		return canonical
	}
	local := strings.TrimPrefix(canonical, country.Code)
	var widths []int
	switch country.Max {
	case 10:
		widths = []int{3, 4, 3}
	case 11:
		widths = []int{3, 4, 4}
	default:
		width := 3
		if country.Max%4 == 0 {
			width = 4
		}
		for left := country.Max; left > 0; left -= width {
			widths = append(widths, width)
		}
	}
	var groups []string
	for _, width := range widths {
		if local == "" {
			break
		}
		if width > len(local) {
			width = len(local)
		}
		groups = append(groups, local[:width])
		local = local[width:]
	}
	return country.Code + strings.Join(groups, " ")
}

func hgXor5(value string) string {
	var builder strings.Builder
	for _, b := range []byte(value) {
		fmt.Fprintf(&builder, "%02x", b^5)
	}
	return builder.String()
}

// hgInternationalGorgon 非 +86 登录请求使用的标准 RC4 Gorgon（对齐 hongguo-player v1.2.4 mode-4）。
// 注意：同仓 hgOldGorgon / hongguoLVGorgon 使用不带交换的 KSA 变体，与标准 RC4 算法不同，不可合并。
func hgInternationalGorgon(query string, body []byte, ts uint32, nonce uint16) string {
	queryHash := md5.Sum([]byte(query))
	var bodyHash [16]byte
	if len(body) > 0 {
		bodyHash = md5.Sum(body)
	}
	data := make([]byte, 20)
	copy(data, queryHash[:4])
	copy(data[4:], bodyHash[:4])
	binary.LittleEndian.PutUint32(data[12:], 67503104)
	binary.BigEndian.PutUint32(data[16:], ts)
	key := [8]byte{0x4a, 0x40, 0x16, byte(nonce >> 8), 0x47, 0x6c, 1, byte(nonce)}
	cipher, _ := rc4.NewCipher(key[:])
	cipher.XORKeyStream(data, data)
	for i := range data {
		data[i] = bits.RotateLeft8(data[i], 4)
		next := data[0]
		if i < len(data)-1 {
			next = data[i+1]
		}
		data[i] = ^(bits.Reverse8(data[i]^next) ^ 20)
	}
	header := []byte{0x84, 4, byte(nonce), byte(nonce >> 8), 0x40, 1}
	return hex.EncodeToString(append(header, data...))
}

func hgSignInternationalPassport(pairs [][2]string, body []byte, nowMillis int64, random []byte) (string, map[string]string, error) {
	values := url.Values{}
	for _, pair := range pairs {
		if pair[0] != "_rticket" {
			values.Set(pair[0], pair[1])
		}
	}
	ts := uint32(nowMillis / 1000)
	var bodyForBranch []byte
	if len(body) > 0 {
		bodyForBranch = body
	}
	var raw string
	var ticket string
	found := false
	// 对齐 hongguo-player v1.2.4 Session.send：签名前调谐 _rticket 落入 branch 2。
	for i := int64(0); i < 256; i++ {
		ticket = strconv.FormatInt(nowMillis+i, 10)
		values.Set("_rticket", ticket)
		raw = values.Encode()
		if hgOldBranchOf(raw, bodyForBranch, ts) == 2 {
			found = true
			break
		}
	}
	if !found {
		return "", nil, errors.New("请求签名失败，请重试")
	}
	entropy := random
	if len(entropy) == 0 {
		entropy = make([]byte, 14)
		if _, err := io.ReadFull(rand.Reader, entropy); err != nil {
			return "", nil, err
		}
	} else if len(entropy) < 14 {
		return "", nil, errors.New("请求签名随机数不足")
	}
	trace := fmt.Sprintf("%08x10%x", uint32(nowMillis), entropy[6:14])
	headers := map[string]string{
		"X-Khronos":       strconv.FormatUint(uint64(ts), 10),
		"X-SS-Req-Ticket": ticket,
		"X-Argus":         base64.StdEncoding.EncodeToString(hgCurLE32(ts)),
		"X-Ladon":         base64.StdEncoding.EncodeToString(hgCurBE32(ts)),
		"X-Helios":        hgCurHelios(uint64(ts), "1588093228", "8662", binary.LittleEndian.Uint32(entropy[2:6])),
		"X-Gorgon":        hgInternationalGorgon(raw, body, ts, binary.LittleEndian.Uint16(entropy[:2])),
		"X-TT-Trace-Id":   "00-" + trace + "-" + trace[:16] + "-01",
	}
	if len(body) > 0 {
		stub := md5.Sum(body)
		headers["X-SS-STUB"] = strings.ToUpper(hex.EncodeToString(stub[:]))
	}
	return raw, headers, nil
}

func hgPhoneQueryPairs(device *hgAccountDevice) [][2]string {
	return [][2]string{
		{"ac", "wifi"}, {"aid", "8662"}, {"app_name", "novelread"}, {"channel", "update_64"},
		{"device_brand", "Redmi"}, {"device_id", device.DeviceID}, {"device_platform", "android"},
		{"device_type", "25053RT47C"}, {"dpi", "520"}, {"iid", device.IID}, {"language", "zh"},
		{"manifest_version_code", "73532"}, {"os", "android"}, {"os_api", "36"}, {"os_version", "16"},
		{"resolution", "1280*2772"}, {"ssmix", "a"}, {"update_version_code", "73532"},
		{"version_code", "73532"}, {"version_name", "7.3.5.32"}, {"cdid", device.CDID},
		{"openudid", device.OpenUDID},
	}
}

func (downloader *Downloader) hgPassportPost(ctx context.Context, state *hgPhoneLoginState, apiPath string, form url.Values) (map[string]any, error) {
	body := []byte(form.Encode())
	var query string
	var headers map[string]string
	var err error
	if !strings.HasPrefix(state.phone, "+86") {
		query, headers, err = hgSignInternationalPassport(hgPhoneQueryPairs(state.device), body, time.Now().UnixMilli(), nil)
	} else {
		query, headers, err = hgCurSignBranchNoTS(hgPhoneQueryPairs(state.device), time.Now().UnixMilli(), state.device.DeviceID, "7.3.5.32", body, nil, 0)
	}
	if err != nil {
		return nil, errors.New("请求签名失败，请重试")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, hgPassportBase+apiPath+"?"+query, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	request.Header.Set("User-Agent", hgAccountWriteUA)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("X-XS-From-Web", "0")
	request.Header.Set("Sdk-Version", "2")
	request.Header.Set("Passport-Sdk-Version", "5051452")
	request.Header.Set("X-Vc-Bdturing-Sdk-Version", "4.0.3.cn")
	request.Header.Set("Lc", "101")
	request.Header.Set("X-SS-DP", "8662")
	region := state.cookies["store-region"]
	if region == "" {
		region = "cn"
	}
	request.Header.Set("X-Tt-Store-Region", region)
	request.Header.Set("X-Tt-Store-Region-Src", "did")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	if state.token != "" {
		request.Header.Set("X-Tt-Token", state.token)
	}
	if header := hgCookieHeader(state.cookies); header != "" {
		request.Header.Set("Cookie", header)
	}
	status, responseHeader, content, err := downloader.hgAccountDo(ctx, request, 20*time.Second)
	if err != nil {
		return nil, errors.New("红果账号服务连接失败，请稍后重试")
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("红果账号服务暂不可用（%d）", status)
	}
	hgCookieAbsorb(state.cookies, responseHeader)
	if token := responseHeader.Get("X-Tt-Token"); token != "" {
		state.token = token
	}
	return hgAccountDecodeJSON(content)
}

func hgPassportData(payload map[string]any) map[string]any {
	if data := hgAccountMap(payload["data"]); data != nil {
		return data
	}
	return map[string]any{}
}

func hgPassportErrorCode(payload map[string]any) string {
	data := hgPassportData(payload)
	if data["error_code"] != nil {
		return hgAccountString(data["error_code"])
	}
	return hgAccountString(payload["error_code"])
}

func hgPassportOK(payload map[string]any) bool {
	code := hgPassportErrorCode(payload)
	return hgAccountString(payload["message"]) == "success" && (code == "" || code == "0")
}

func hgPassportFailure(payload map[string]any, fallback string) error {
	data := hgPassportData(payload)
	message := strings.TrimSpace(hgAccountString(data["description"]))
	if message == "" {
		message = strings.TrimSpace(hgAccountString(payload["description"]))
	}
	if message == "" || strings.ContainsAny(message, "\r\n") || strings.Contains(message, "http") || len([]rune(message)) > 120 {
		message = fallback
	}
	code := hgPassportErrorCode(payload)
	if code != "" && code != "0" && !strings.Contains(message, code) {
		message = fmt.Sprintf("%s（错误码 %s）", message, code)
	}
	return errors.New(hgAccountLongDigitPattern.ReplaceAllString(message, "***"))
}

func hgPhoneForm(phone string) url.Values {
	return url.Values{
		"mobile": {hgXor5(hgPassportWirePhone(phone))}, "account_sdk_source": {"app"},
		"passport_support_flow": {"captcha,verify"}, "mix_mode": {"1"},
	}
}

func (downloader *Downloader) hgEnsurePhoneState(ctx context.Context, phone string) (*hgPhoneLoginState, error) {
	hgAccountState.Lock()
	state := hgAccountState.phone
	hgAccountState.Unlock()
	if state != nil && state.phone == phone {
		return state, nil
	}
	device, err := downloader.hgRegisterAccountDevice(ctx)
	if err != nil {
		return nil, err
	}
	fresh := &hgPhoneLoginState{
		device:  device,
		cookies: map[string]string{"install_id": device.IID},
		phone:   phone,
	}
	hgAccountState.Lock()
	if hgAccountState.phone != nil && hgAccountState.phone.phone == phone {
		state = hgAccountState.phone
	} else {
		hgAccountState.phone = fresh
		state = fresh
	}
	hgAccountState.Unlock()
	return state, nil
}

func (downloader *Downloader) hgPhoneSend(ctx context.Context, rawPhone string) (map[string]any, error) {
	phone, err := hgNormalizePhone(rawPhone)
	if err != nil {
		return nil, err
	}
	state, err := downloader.hgEnsurePhoneState(ctx, phone)
	if err != nil {
		return nil, err
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	form := hgPhoneForm(phone)
	form.Set("auto_read", "0")
	form.Set("unbind_exist", "34")
	form.Set("type", hgXor5("24"))
	payload, err := downloader.hgPassportPost(ctx, state, "/passport/mobile/send_code/v1/", form)
	if err != nil {
		return nil, err
	}
	if !hgPassportOK(payload) {
		return nil, hgPassportFailure(payload, "验证码发送失败")
	}
	state.code = ""
	state.mfa = nil
	return map[string]any{"sent": true}, nil
}

func hgParseMFA(data map[string]any) *hgPhoneMFA {
	mfa := &hgPhoneMFA{
		encryptUID: hgAccountString(data["encrypt_uid"]),
		codeKey:    hgAccountString(data["sms_code_key"]),
	}
	if params := hgAccountMap(data["event_params"]); params != nil {
		mfa.logID = hgAccountString(params["log_id"])
	}
	for _, item := range hgAccountList(data["verify_ways"]) {
		way := hgAccountMap(item)
		if way == nil {
			continue
		}
		if hgAccountString(way["verify_way"]) == "upsms" || hgAccountString(way["sms_content"]) != "" {
			mfa.content = hgAccountString(way["sms_content"])
			mfa.number = hgAccountString(way["channel_mobile"])
			break
		}
	}
	if mfa.encryptUID == "" || mfa.codeKey == "" || mfa.number == "" || mfa.content == "" {
		return nil
	}
	return mfa
}

func (downloader *Downloader) hgPhoneSessionDone(ctx context.Context, state *hgPhoneLoginState) (map[string]any, error) {
	if state.cookies["sessionid"] == "" && state.cookies["sessionid_ss"] == "" {
		return nil, errors.New("登录未返回会话，请重试")
	}
	cookie := hgCookieHeader(state.cookies)
	device := state.device
	hgAccountState.Lock()
	if hgAccountState.phone == state {
		hgAccountState.phone = nil
	}
	hgAccountState.Unlock()
	status, err := downloader.hgAccountVerifyAndSave(ctx, cookie, "phone", device)
	if err != nil {
		return nil, err
	}
	return hgAccountStatusMap(status, "signed-in"), nil
}

func hgAccountStatusMap(status hgAccountStatus, state string) map[string]any {
	return map[string]any{
		"status": state, "loggedIn": status.LoggedIn, "expired": status.Expired,
		"uid": status.UID, "name": status.Name, "avatar": status.Avatar, "vip": status.VIP,
	}
}

func (downloader *Downloader) hgPhoneSMSLogin(ctx context.Context, state *hgPhoneLoginState, ticket, codeKey string) (map[string]any, error) {
	form := hgPhoneForm(state.phone)
	form.Set("code", hgXor5(state.code))
	if ticket != "" {
		form.Set("passport_mfa_retry_tag", "1")
		form.Set("sms_code_key", hgXor5(codeKey))
		form.Set("verify_ticket", ticket)
	}
	return downloader.hgPassportPost(ctx, state, "/passport/mobile/sms_login/", form)
}

func (downloader *Downloader) hgPhoneLogin(ctx context.Context, rawPhone, code string) (map[string]any, error) {
	if matched, _ := regexp.MatchString(`^[0-9]{4,8}$`, code); !matched {
		return nil, errors.New("请输入短信里的验证码")
	}
	var state *hgPhoneLoginState
	if strings.TrimSpace(rawPhone) != "" {
		phone, err := hgNormalizePhone(rawPhone)
		if err != nil {
			return nil, err
		}
		state, err = downloader.hgEnsurePhoneState(ctx, phone)
		if err != nil {
			return nil, err
		}
	} else {
		hgAccountState.Lock()
		state = hgAccountState.phone
		hgAccountState.Unlock()
		if state == nil || state.phone == "" {
			return nil, errors.New("请先获取验证码")
		}
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	state.code = code
	state.mfa = nil
	payload, err := downloader.hgPhoneSMSLogin(ctx, state, "", "")
	if err != nil {
		return nil, err
	}
	if !hgPassportOK(payload) {
		if mfa := hgParseMFA(hgPassportData(payload)); mfa != nil {
			state.mfa = mfa
			return map[string]any{"status": "mfa", "mfaNumber": mfa.number, "mfaContent": mfa.content}, nil
		}
		return nil, hgPassportFailure(payload, "登录失败，请重试")
	}
	return downloader.hgPhoneSessionDone(ctx, state)
}

func (downloader *Downloader) hgPhoneVerify(ctx context.Context) (map[string]any, error) {
	hgAccountState.Lock()
	if hgAccountState.verifying {
		hgAccountState.Unlock()
		return map[string]any{"status": "pending"}, nil
	}
	hgAccountState.verifying = true
	state := hgAccountState.phone
	hgAccountState.Unlock()
	defer func() {
		hgAccountState.Lock()
		hgAccountState.verifying = false
		hgAccountState.Unlock()
	}()
	if state == nil {
		return nil, errors.New("验证已结束，请重新获取验证码")
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.mfa == nil {
		return nil, errors.New("验证已结束，请重新获取验证码")
	}
	mfa := state.mfa
	bizParams, _ := json.Marshal(map[string]any{"passport_mfa_retry_tag": "1", "sms_code_key": mfa.codeKey})
	form := url.Values{
		"encrypt_uid": {mfa.encryptUID}, "verify_ticket": {""}, "verify_scene": {"sms_login"},
		"verify_reason": {"ato"}, "copywriting_key": {"sms_login"},
		"ies_safety_diversion_tag": {"mfa"}, "new_verify_flow": {""},
		"new_authn_sdk_version": {"1.1.31"}, "new_authn_sdk_verify_reason": {"ato"},
		"new_authn_sdk_verify_scene": {"sms_login"}, "request_tag_from": {"h5"},
		"biz_params": {string(bizParams)}, "new_authn_sdk_log_id": {mfa.logID},
	}
	payload, err := downloader.hgPassportPost(ctx, state, "/passport/upsms/verify/", form)
	if err != nil {
		return nil, err
	}
	if hgPassportErrorCode(payload) == "1045" {
		return map[string]any{"status": "pending"}, nil
	}
	expiredText := func(p map[string]any) bool {
		description := hgAccountString(hgPassportData(p)["description"])
		return strings.Contains(description, "过期") || strings.Contains(description, "失效") ||
			strings.Contains(description, "长时间未操作")
	}
	if !hgPassportOK(payload) {
		if expiredText(payload) {
			state.mfa = nil
			return nil, errors.New("红果已结束本次短信验证，请重新获取验证码")
		}
		return nil, hgPassportFailure(payload, "短信验证未通过")
	}
	data := hgPassportData(payload)
	ticket := hgAccountString(data["ticket"])
	if ticket == "" {
		ticket = hgAccountString(data["verify_ticket"])
	}
	if ticket == "" {
		return nil, errors.New("验证响应缺少登录票据")
	}
	loginPayload, err := downloader.hgPhoneSMSLogin(ctx, state, ticket, mfa.codeKey)
	if err != nil {
		return nil, err
	}
	if !hgPassportOK(loginPayload) {
		if expiredText(loginPayload) {
			state.mfa = nil
			return nil, errors.New("红果已结束本次短信验证，请重新获取验证码")
		}
		return nil, hgPassportFailure(loginPayload, "验证后登录失败，请重试")
	}
	return downloader.hgPhoneSessionDone(ctx, state)
}

// ── 官网扫码登录（照 GuoDuo account-session.js）──────────────────────

func (downloader *Downloader) hgQRStart(ctx context.Context) (map[string]any, error) {
	cookies := map[string]string{}
	payload, err := downloader.hgAccountWebJSON(ctx, "/passport/web/get_qrcode/",
		url.Values{"next": {hgWebBase + "/"}}, cookies)
	if err != nil {
		return nil, err
	}
	data, err := hgAccountWebData(payload)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(hgAccountString(data["token"]))
	source := strings.TrimSpace(hgAccountString(data["qrcode"]))
	if token == "" || source == "" {
		return nil, errors.New("红果登录二维码格式已变化")
	}
	image := source
	if !strings.HasPrefix(strings.ToLower(image), "data:image/") {
		if at := strings.LastIndex(image, "base64,"); at >= 0 {
			image = image[at+len("base64,"):]
		}
		image = "data:image/png;base64," + image
	}
	expiresIn := int64(hgAccountNumber(data["expire_time"]))
	now := time.Now().Unix()
	if expiresIn > 1_000_000_000 {
		expiresIn -= now
	}
	if expiresIn <= 0 || expiresIn > 600 {
		expiresIn = 180
	}
	loginID := uuidLike()
	hgAccountState.Lock()
	hgAccountState.qr = &hgQRLoginState{
		id: loginID, token: token, cookies: cookies,
		expiresAt: time.Now().Add(time.Duration(expiresIn) * time.Second),
	}
	hgAccountState.Unlock()
	return map[string]any{"loginId": loginID, "image": image, "expiresIn": expiresIn}, nil
}

func (downloader *Downloader) hgQRFollowRedirect(ctx context.Context, location string, cookies map[string]string) error {
	current := location
	for count := 0; count < 5; count++ {
		parsed, err := url.Parse(current)
		if err != nil {
			return errors.New("登录确认跳转无效")
		}
		if !parsed.IsAbs() {
			base, _ := url.Parse(hgWebBase + "/")
			parsed = base.ResolveReference(parsed)
		}
		if parsed.Scheme != "https" ||
			(parsed.Hostname() != "hongguoduanju.com" && !strings.HasSuffix(parsed.Hostname(), ".hongguoduanju.com")) {
			return errors.New("登录确认跳转到了不支持的站点")
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
		if err != nil {
			return err
		}
		request.Header.Set("User-Agent", hgWebUA)
		request.Header.Set("Referer", hgWebBase+"/")
		if header := hgCookieHeader(cookies); header != "" {
			request.Header.Set("Cookie", header)
		}
		status, responseHeader, _, err := downloader.hgAccountDo(ctx, request, 15*time.Second)
		if err != nil {
			return errors.New("登录确认连接失败，请稍后重试")
		}
		hgCookieAbsorb(cookies, responseHeader)
		if status >= 300 && status < 400 && responseHeader.Get("Location") != "" {
			current = responseHeader.Get("Location")
			continue
		}
		if status != http.StatusOK {
			return fmt.Errorf("登录确认失败（HTTP %d）", status)
		}
		return nil
	}
	return errors.New("登录确认跳转次数过多")
}

func (downloader *Downloader) hgQRPoll(ctx context.Context, loginID string) (map[string]any, error) {
	hgAccountState.Lock()
	state := hgAccountState.qr
	hgAccountState.Unlock()
	if state == nil || state.id != loginID {
		return nil, errors.New("扫码会话已失效，请重新获取二维码")
	}
	if time.Now().After(state.expiresAt) {
		hgAccountState.Lock()
		if hgAccountState.qr == state {
			hgAccountState.qr = nil
		}
		hgAccountState.Unlock()
		return map[string]any{"status": "expired"}, nil
	}
	payload, err := downloader.hgAccountWebJSON(ctx, "/passport/web/check_qrconnect/",
		url.Values{"next": {hgWebBase + "/"}, "token": {state.token}}, state.cookies)
	if err != nil {
		return nil, err
	}
	data, err := hgAccountWebData(payload)
	if err != nil {
		return nil, err
	}
	qrStatus := hgAccountString(data["status"])
	if qrStatus == "5" || qrStatus == "expired" {
		hgAccountState.Lock()
		if hgAccountState.qr == state {
			hgAccountState.qr = nil
		}
		hgAccountState.Unlock()
		return map[string]any{"status": "expired"}, nil
	}
	if qrStatus != "3" && qrStatus != "confirmed" {
		return map[string]any{"status": "pending"}, nil
	}
	if redirect := hgAccountString(data["redirect_url"]); redirect != "" {
		if err := downloader.hgQRFollowRedirect(ctx, redirect, state.cookies); err != nil {
			return nil, err
		}
	}
	if state.cookies["sessionid"] == "" && state.cookies["sessionid_ss"] == "" {
		return map[string]any{"status": "pending"}, nil
	}
	hgAccountState.Lock()
	if hgAccountState.qr == state {
		hgAccountState.qr = nil
	}
	hgAccountState.Unlock()
	cookie := hgCookieHeader(state.cookies)
	// 扫码会话的账号读请求用匿名设备身份；注册失败时先保存会话，读时再补注册。
	device, _ := downloader.hgRegisterAccountDevice(ctx)
	status, err := downloader.hgAccountVerifyAndSave(ctx, cookie, "qr", device)
	if err != nil {
		return nil, err
	}
	return hgAccountStatusMap(status, "signed-in"), nil
}

// ── 云端读取：历史 / 收藏 / 预约（照 GuoDuo account-feed.cjs）─────────

type hgCloudHistoryItem struct {
	SeriesID    string  `json:"seriesId"`
	Title       string  `json:"title"`
	Cover       string  `json:"cover"`
	Episodes    int     `json:"episodes"`
	EpisodeID   string  `json:"episodeId"`
	VidIndex    int     `json:"vidIndex"`
	Position    float64 `json:"position"`
	Duration    float64 `json:"duration"`
	UpdatedAtMS int64   `json:"updatedAtMs"`
}

func hgParseHistoryRows(data map[string]any) []hgCloudHistoryItem {
	items := []hgCloudHistoryItem{}
	for _, rowValue := range hgAccountList(data["data_list"]) {
		row := hgAccountMap(rowValue)
		if row == nil || row["is_delete"] == true {
			continue
		}
		seriesID := hgAccountIDOf(row["book_id_str"])
		if seriesID == "" {
			seriesID = hgAccountIDOf(row["book_id"])
		}
		if seriesID == "" {
			seriesID = hgAccountIDOf(row["series_id"])
		}
		episodeID := hgAccountIDOf(row["vid"])
		if episodeID == "" {
			episodeID = hgAccountIDOf(row["item_id"])
		}
		if seriesID == "" || episodeID == "" {
			continue
		}
		title := hgAccountCleanText(row["series_title"])
		if title == "" {
			title = hgAccountCleanText(row["book_name"])
		}
		if title == "" {
			title = "剧集 " + seriesID
		}
		cover := hgAccountCover(row["series_cover_url"])
		if cover == "" {
			cover = hgAccountCover(row["thumb_url"])
		}
		if cover == "" {
			cover = hgAccountCover(row["cover"])
		}
		positionMS := hgAccountNumber(row["current_play_position"])
		if row["current_play_position"] == nil {
			positionMS = hgAccountNumber(row["current_play_time"])
		}
		durationMS := hgAccountNumber(row["duration"])
		if row["duration"] == nil {
			durationMS = hgAccountNumber(row["current_total_time"])
		}
		episodes := int(hgAccountNumber(row["episode_cnt"]))
		if episodes == 0 {
			episodes = int(hgAccountNumber(row["episode_count"]))
		}
		updated := hgAccountMillis(row["read_timestamp_ms"])
		if updated == 0 {
			updated = hgAccountMillis(row["last_watch_time"])
		}
		items = append(items, hgCloudHistoryItem{
			SeriesID: seriesID, Title: title, Cover: cover, Episodes: episodes,
			EpisodeID: episodeID, VidIndex: int(hgAccountNumber(row["vid_index"])),
			Position: positionMS / 1000, Duration: durationMS / 1000, UpdatedAtMS: updated,
		})
	}
	return items
}

func (downloader *Downloader) hgAccountHistory(ctx context.Context, session *hgAccountSession) ([]hgCloudHistoryItem, error) {
	rows := []hgCloudHistoryItem{}
	offset := int64(0)
	for page := 0; page < 10 && len(rows) < 300; page++ {
		first := "false"
		if page == 0 {
			first = "true"
		}
		data, err := downloader.hgAccountGet(ctx, session, "/reading/bookapi/read_history/list/v1/", [][2]string{
			{"book_type", "2"}, {"limit", "0"}, {"offset", strconv.FormatInt(offset, 10)},
			{"last_min_read_timestamp_ms", "0"}, {"full_field", "true"},
			{"is_first_load", first}, {"query_soft_deleted", "false"},
		})
		if err != nil {
			return nil, err
		}
		pageRows := hgParseHistoryRows(data)
		rows = append(rows, pageRows...)
		next := int64(hgAccountNumber(data["next_offset"]))
		if data["has_more"] != true || next <= offset || len(hgAccountList(data["data_list"])) == 0 {
			break
		}
		offset = next
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].UpdatedAtMS > rows[j].UpdatedAtMS })
	seen := map[string]bool{}
	items := []hgCloudHistoryItem{}
	for _, row := range rows {
		if seen[row.SeriesID] {
			continue
		}
		seen[row.SeriesID] = true
		items = append(items, row)
		if len(items) >= 300 {
			break
		}
	}
	return items, nil
}

type hgCloudFavoriteItem struct {
	SeriesID      string `json:"seriesId"`
	Title         string `json:"title"`
	Cover         string `json:"cover"`
	Episodes      int    `json:"episodes"`
	CollectedAtMS int64  `json:"collectedAtMs"`
}

func hgParseFavoriteRows(data map[string]any) []hgCloudFavoriteItem {
	items := []hgCloudFavoriteItem{}
	seen := map[string]bool{}
	for _, rowValue := range hgAccountList(data["video_shelf_info"]) {
		row := hgAccountMap(rowValue)
		if row == nil {
			continue
		}
		video := hgAccountMap(row["video_data"])
		if video == nil {
			video = row
		}
		seriesID := hgAccountIDOf(video["series_id_str"])
		if seriesID == "" {
			seriesID = hgAccountIDOf(video["series_id"])
		}
		if seriesID == "" {
			seriesID = hgAccountIDOf(row["series_id"])
		}
		if seriesID == "" {
			seriesID = hgAccountIDOf(row["book_id"])
		}
		if seriesID == "" || seen[seriesID] {
			continue
		}
		seen[seriesID] = true
		title := hgAccountCleanText(row["series_title"])
		if title == "" {
			title = hgAccountCleanText(video["title"])
		}
		if title == "" {
			title = hgAccountCleanText(video["series_title"])
		}
		if title == "" {
			title = "剧集 " + seriesID
		}
		cover := hgAccountCover(row["series_cover_url"])
		if cover == "" {
			cover = hgAccountCover(video["cover_url"])
		}
		if cover == "" {
			cover = hgAccountCover(video["cover"])
		}
		if cover == "" {
			cover = hgAccountCover(video["thumb_url"])
		}
		items = append(items, hgCloudFavoriteItem{
			SeriesID: seriesID, Title: title, Cover: cover,
			Episodes:      int(hgAccountNumber(video["episode_cnt"])),
			CollectedAtMS: hgAccountMillis(row["collect_time"]),
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].CollectedAtMS > items[j].CollectedAtMS })
	return items
}

func (downloader *Downloader) hgAccountFavorites(ctx context.Context, session *hgAccountSession) ([]hgCloudFavoriteItem, error) {
	data, err := downloader.hgAccountGet(ctx, session, "/reading/bookapi/bookshelf/video/info/v1/",
		[][2]string{{"offset", "0"}, {"count", "0"}})
	if err != nil {
		return nil, err
	}
	return hgParseFavoriteRows(data), nil
}

type hgCloudReservationItem struct {
	SeriesID string `json:"seriesId"`
	Title    string `json:"title"`
	Cover    string `json:"cover"`
	Episodes int    `json:"episodes"`
	Upcoming bool   `json:"upcoming"`
	Heat     string `json:"heat,omitempty"`
}

func hgParseReservationRows(data map[string]any, online bool) []hgCloudReservationItem {
	items := []hgCloudReservationItem{}
	for _, rowValue := range hgAccountList(data["subscribe_items"]) {
		row := hgAccountMap(rowValue)
		if row == nil {
			continue
		}
		subscribe := hgAccountMap(row["subscribe_data"])
		if subscribe == nil {
			subscribe = map[string]any{}
		}
		isOnline := online
		if value, ok := row["is_online"].(bool); ok {
			isOnline = value
		}
		var seriesID string
		if isOnline {
			seriesID = hgAccountIDOf(subscribe["series_id"])
			if seriesID == "" {
				seriesID = hgAccountIDOf(row["item_id"])
			}
		} else {
			seriesID = hgAccountIDOf(row["item_id"])
			if seriesID == "" {
				seriesID = hgAccountIDOf(subscribe["series_id"])
			}
		}
		if seriesID == "" {
			continue
		}
		title := hgAccountCleanText(subscribe["title"])
		if title == "" {
			title = hgAccountCleanText(row["name"])
		}
		if title == "" {
			title = hgAccountCleanText(row["title"])
		}
		if title == "" {
			title = "剧集 " + seriesID
		}
		cover := hgAccountCover(subscribe["cover"])
		if cover == "" {
			cover = hgAccountCover(row["cover"])
		}
		item := hgCloudReservationItem{
			SeriesID: seriesID, Title: title, Cover: cover,
			Episodes: int(hgAccountNumber(subscribe["episode_cnt"])),
			Upcoming: !isOnline,
		}
		if !isOnline {
			publishMS := hgAccountMillis(row["expected_publish_time"])
			if publishMS == 0 {
				publishMS = hgAccountMillis(row["schedule_publish_time"])
			}
			if publishMS > 0 {
				date := time.UnixMilli(publishMS).In(time.FixedZone("CST", 8*3600))
				item.Heat = fmt.Sprintf("%d月%d日上线", int(date.Month()), date.Day())
			} else {
				item.Heat = "待上线"
			}
		}
		items = append(items, item)
	}
	return items
}

// hgAccountReservations 已上线/待上线两批分别拉，照 GuoDuo 每批 catch 的语义：
// 单批失败另一批照常返回并标 partial，两批都失败才报错（登录失效除外）。
func (downloader *Downloader) hgAccountReservations(ctx context.Context, session *hgAccountSession) ([]hgCloudReservationItem, bool, error) {
	items := []hgCloudReservationItem{}
	var lastErr error
	succeeded := 0
	for _, online := range []bool{true, false} {
		data, err := downloader.hgAccountGet(ctx, session, "/reading/user/subscribe/list/v1/", [][2]string{
			{"offset", "0"}, {"limit", "50"}, {"is_online", strconv.FormatBool(online)},
			{"tab_type", "13"}, {"session_id", ""}, {"subscribe_order_type", "0"},
			{"swipe_type", "0"}, {"need_calendar_schema", "false"}, {"subscribe_offset", "0"},
		})
		if err != nil {
			if errors.Is(err, errHGSessionExpired) {
				return nil, false, err
			}
			lastErr = err
			continue
		}
		succeeded++
		items = append(items, hgParseReservationRows(data, online)...)
	}
	if succeeded == 0 && lastErr != nil {
		return nil, false, lastErr
	}
	return items, lastErr != nil, nil
}

// ── 写回：收藏 / 播放进度（旧方言分支 2 签名，照 GuoDuo account-feed.cjs）──

func hgAccountWritePairs(device *hgAccountDevice) [][2]string {
	return [][2]string{
		{"ac", "wifi"}, {"aid", "8662"}, {"app_name", "novelread"}, {"channel", "update_64"},
		{"device_brand", "Redmi"}, {"device_id", device.DeviceID}, {"device_platform", "android"},
		{"device_type", "25053RT47C"}, {"dpi", "520"}, {"iid", device.IID}, {"language", "zh"},
		{"manifest_version_code", "73532"}, {"os", "android"}, {"os_api", "36"}, {"os_version", "16"},
		{"resolution", "1280*2772"}, {"ssmix", "a"}, {"update_version_code", "73532"},
		{"version_code", "73532"}, {"version_name", "7.3.5.32"}, {"cdid", device.CDID},
		{"compliance_status", "0"},
	}
}

func (downloader *Downloader) hgAccountWrite(ctx context.Context, session *hgAccountSession, apiPath string, body []byte, what string) error {
	device, err := downloader.hgAccountEnsureDevice(ctx, session)
	if err != nil {
		return err
	}
	query, headers, err := hgOldSignAccountWrite(hgAccountWritePairs(device),
		hgAccountWriteBase, apiPath, body, device, time.Now().UnixMilli(), hgOldRandomParams())
	if err != nil {
		return errors.New("请求签名失败，请重试")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, hgAccountWriteBase+apiPath+"?"+query, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	request.Header.Set("Cookie", session.Cookie)
	status, responseHeader, content, err := downloader.hgAccountDo(ctx, request, 15*time.Second)
	if err != nil {
		if errors.Is(err, errHGAccountTooLarge) {
			return err
		}
		return errors.New("网络连接失败，请稍后重试")
	}
	payload, decodeErr := hgAccountDecodeJSONDiag(content, status, responseHeader.Get("Content-Type"))
	if status != http.StatusOK || decodeErr != nil {
		// 区分服务端拒绝与响应不可解析，诊断信息不含响应内容。
		return fmt.Errorf("%s失败：%w", what, decodeErr)
	}
	code := int64(hgAccountNumber(payload["code"]))
	if payload["code"] == nil {
		code = int64(hgAccountNumber(payload["Code"]))
	}
	message := hgAccountString(payload["message"])
	if code == 100004 || code == 103006 || strings.Contains(strings.ToLower(message), "session_expired") {
		return errHGSessionExpired
	}
	if code != 0 {
		if message != "" && !strings.EqualFold(message, "success") {
			return fmt.Errorf("%s失败（%d %s）", what, code, hgAccountLongDigitPattern.ReplaceAllString(message, "***"))
		}
		return fmt.Errorf("%s失败（%d）", what, code)
	}
	return nil
}

func (downloader *Downloader) hgAccountSetFavorite(ctx context.Context, session *hgAccountSession, seriesID string, add bool) (map[string]any, error) {
	if !hgNumericID(seriesID) {
		return nil, errors.New("剧集编号无效")
	}
	now := time.Now().UnixMilli()
	operateType := 0
	what := "加入收藏"
	if !add {
		operateType = 1
		what = "取消收藏"
	}
	body, _ := json.Marshal(map[string]any{
		"book_id_list": []string{seriesID},
		"is_cancelled": false,
		"modify_time":  []int64{now},
		"update_bookshelf_video_list": []map[string]any{{
			"book_id": seriesID, "book_type": 2, "group_name": "",
			"modify_time": now, "video_shelf_operate_type": operateType,
		}},
	})
	if err := downloader.hgAccountWrite(ctx, session, "/reading/bookapi/bookshelf/video/update/v1/", body, what); err != nil {
		return nil, err
	}
	// 写完回读确认：签名不对时服务端会静默丢弃，只有回读能发现。
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return map[string]any{"ok": true, "confirmed": false}, nil
			case <-time.After(time.Second):
			}
		}
		favorites, err := downloader.hgAccountFavorites(ctx, session)
		if err != nil {
			continue
		}
		found := false
		for _, item := range favorites {
			if item.SeriesID == seriesID {
				found = true
				break
			}
		}
		if found == add {
			return map[string]any{"ok": true, "confirmed": true}, nil
		}
	}
	return map[string]any{"ok": true, "confirmed": false}, nil
}

// hgProgressBodies 构造进度上报与历史更新两个请求体；book_id/vid 在官方请求里是数字，
// 超出 JS 安全整数，照 GuoDuo 用占位符再去掉引号。
func hgProgressBodies(seriesID, episodeID string, index int, positionMS, nowMS int64) (progressBody, historyBody []byte) {
	episode := index + 1
	if episode < 1 {
		episode = 1
	}
	if positionMS < 0 {
		positionMS = 0
	}
	progressBody, _ = json.Marshal(map[string]any{"books": []map[string]any{{
		"book_id": seriesID, "book_type": 2, "item_id": episodeID,
		"read_timestamp_ms": nowMS, "current_play_time": positionMS,
		"player_cumulative_total_duration": 0, "vid_index": episode,
		"channel_id": 0, "cur_channel_id": 0, "page_index": 0,
		"page_progress_rate": 0.0, "paragraph_offset": 0, "progress_type": 0,
		"tone_id": 0, "check_timestamp": false, "is_listen_mode": false,
		"is_local_book": false, "listen_and_read": false,
	}}})
	history := map[string]any{"update_datas": []map[string]any{{
		"book_id": "@@" + seriesID + "@@", "book_type": 2, "is_delete": false,
		"read_timestamp_ms": nowMS, "update_timestamp_ms": nowMS, "recent_reads": 0,
		"tone_id": 0, "current_play_position": positionMS,
		"player_accumulate_total_time": positionMS, "vid_index": episode,
		"vid": "@@" + episodeID + "@@", "episode_cnt": 0, "duration": 0,
		"series_play_cnt": 0, "retain_video_play_time": 0, "digged_count": 0,
		"user_digg": false, "is_listen_mode": false, "is_multi_season": 0,
		"season_index": 0, "chapter_index": 0, "is_interactive_game": false,
		"origin_novel_book_id": 0, "meet_guide_comment_tag": false,
		"user_playlet_comment_flag": false, "use_soft_delete": false,
	}}}
	raw, _ := json.Marshal(history)
	historyBody = regexp.MustCompile(`"@@(\d+)@@"`).ReplaceAll(raw, []byte("$1"))
	return progressBody, historyBody
}

func (downloader *Downloader) hgAccountReportProgress(ctx context.Context, session *hgAccountSession, input hgAccountInput) (map[string]any, error) {
	if !hgNumericID(input.SeriesID) {
		return nil, errors.New("剧集编号无效")
	}
	vid := hgEpisodeVid(input.EpisodeID)
	if vid == "" && strings.TrimSpace(input.EpisodeID) == "" {
		// 存量补报：本地历史只有集号，按详情分集表解析 vid。
		detail, err := downloader.hongguoAppDetail(ctx, input.SeriesID)
		if err != nil {
			return nil, errors.New("解析分集编号失败，请稍后重试")
		}
		vid = hgVidFromChapters(detail.Chapters, input.Index)
	}
	if vid == "" {
		return nil, errors.New("剧集编号无效")
	}
	progressBody, historyBody := hgProgressBodies(input.SeriesID, vid, input.Index, input.PositionMS, time.Now().UnixMilli())
	if err := downloader.hgAccountWrite(ctx, session, "/reading/bookapi/read_progress/upload/v1/", progressBody, "同步播放进度"); err != nil {
		return nil, err
	}
	if err := downloader.hgAccountWrite(ctx, session, "/reading/bookapi/read_history/update/v1/", historyBody, "上报观看历史"); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "signedIn": true}, nil
}

// ── action 分发 ───────────────────────────────────────────────────────

func (downloader *Downloader) hongguoAccount(ctx context.Context, command string, input hgAccountInput) (any, error) {
	switch command {
	case "status", "":
		session := downloader.hgAccountCurrentSession()
		if session == nil {
			return hgAccountStatus{}, nil
		}
		// 保活/资料校验：明确过期才登出，网络抖动返回缓存资料。
		if session.LoginType == "qr" {
			if downloader.hgAccountKeepAlive(ctx, session) {
				downloader.hgAccountClearSession()
				return hgAccountStatus{Expired: true}, nil
			}
		} else if profile, err := downloader.hgAccountFetchProfile(ctx, session); err != nil {
			if errors.Is(err, errHGSessionExpired) {
				downloader.hgAccountClearSession()
				return hgAccountStatus{Expired: true}, nil
			}
		} else {
			hgAccountState.Lock()
			if downloader.hgAccountLoadSessionLocked() == session {
				session.Profile = profile
				_ = downloader.hgAccountSaveSessionLocked(session)
			}
			hgAccountState.Unlock()
		}
		return session.status(), nil
	case "qrStart":
		return downloader.hgQRStart(ctx)
	case "qrPoll":
		return downloader.hgQRPoll(ctx, input.LoginID)
	case "qrCancel":
		hgAccountState.Lock()
		if hgAccountState.qr != nil && (input.LoginID == "" || hgAccountState.qr.id == input.LoginID) {
			hgAccountState.qr = nil
		}
		hgAccountState.Unlock()
		return map[string]any{"ok": true}, nil
	case "phoneSend":
		return downloader.hgPhoneSend(ctx, input.Phone)
	case "phoneLogin":
		return downloader.hgPhoneLogin(ctx, input.Phone, input.Code)
	case "phoneVerify":
		return downloader.hgPhoneVerify(ctx)
	case "phoneCancel":
		hgAccountState.Lock()
		hgAccountState.phone = nil
		hgAccountState.Unlock()
		return map[string]any{"ok": true}, nil
	case "logout":
		hgAccountState.Lock()
		hgAccountState.phone = nil
		hgAccountState.qr = nil
		hgAccountState.Unlock()
		downloader.hgAccountClearSession()
		return hgAccountStatus{}, nil
	}

	session := downloader.hgAccountCurrentSession()
	if session == nil {
		if command == "reportProgress" {
			return map[string]any{"ok": false, "signedIn": false}, nil
		}
		return nil, errors.New("尚未登录红果账号")
	}
	var result any
	var err error
	switch command {
	case "history":
		var items []hgCloudHistoryItem
		items, err = downloader.hgAccountHistory(ctx, session)
		result = map[string]any{"items": items}
	case "favorites":
		var items []hgCloudFavoriteItem
		items, err = downloader.hgAccountFavorites(ctx, session)
		result = map[string]any{"items": items}
	case "reservations":
		var items []hgCloudReservationItem
		var partial bool
		items, partial, err = downloader.hgAccountReservations(ctx, session)
		result = map[string]any{"items": items, "partial": partial}
	case "setFavorite":
		result, err = downloader.hgAccountSetFavorite(ctx, session, input.SeriesID, input.Add)
	case "reportProgress":
		result, err = downloader.hgAccountReportProgress(ctx, session, input)
	default:
		return nil, errors.New("不支持的应用操作")
	}
	if errors.Is(err, errHGSessionExpired) {
		downloader.hgAccountClearSession()
	}
	return result, err
}
