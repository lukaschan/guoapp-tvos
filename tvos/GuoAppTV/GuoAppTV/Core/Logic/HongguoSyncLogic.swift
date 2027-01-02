import Foundation

// MARK: - 红果账号同步模型（与 guoapp2 lib/hongguo_account.dart 字段对齐）

struct HongguoAccount: Equatable, Sendable {
    var loggedIn = false
    var expired = false
    var uid = ""
    var name = ""
    var avatar = ""
    var vip = false

    init() {}

    init(dict: [String: Any]) {
        loggedIn = dict["loggedIn"] as? Bool == true
        expired = dict["expired"] as? Bool == true
        uid = dict["uid"] as? String ?? ""
        name = dict["name"] as? String ?? ""
        avatar = dict["avatar"] as? String ?? ""
        vip = dict["vip"] as? Bool == true
    }
}

/// 登录流程的一步结果：signed-in / mfa（上行短信）/ pending / expired。
struct HongguoLoginStep: Sendable {
    var status = ""
    var account = HongguoAccount()
    var mfaNumber = ""
    var mfaContent = ""

    var signedIn: Bool { status == "signed-in" && account.loggedIn }

    init(dict: [String: Any]) {
        status = dict["status"] as? String ?? ""
        account = HongguoAccount(dict: dict)
        mfaNumber = dict["mfaNumber"] as? String ?? ""
        mfaContent = dict["mfaContent"] as? String ?? ""
    }
}

struct HongguoQrLogin: Sendable {
    var loginId = ""
    /// 二维码图片字节（核心给的是 data URI，这里解开）。
    var imageData = Data()
    var expiresIn = 0

    init(dict: [String: Any]) {
        loginId = dict["loginId"] as? String ?? ""
        expiresIn = HongguoSyncLogic.intValue(dict["expiresIn"])
        if let text = dict["image"] as? String,
           let comma = text.firstIndex(of: ","),
           let data = Data(base64Encoded: String(text[text.index(after: comma)...])) {
            imageData = data
        }
    }
}

struct HongguoCloudHistoryItem: Equatable, Sendable {
    var seriesId = ""
    var title = "短剧"
    var cover = ""
    var episodes = 0
    var episodeId = ""
    /// 云端 vid_index 是 1 基集号，0 表示未知，按第 1 集处理。
    var vidIndex = 0
    var position = 0.0
    var duration = 0.0
    var updatedAtMs: Int64 = 0

    var episode: Int { vidIndex > 0 ? vidIndex : 1 }
    var dramaID: String { "hongguo:\(seriesId)" }
    /// 云端 duration 有时是全剧总时长（远超单集），不可信时置 0，避免误判已看完。
    var trustedDuration: Double {
        duration > 0 && duration <= 6 * 3600 && position <= duration ? duration : 0
    }
    var trustedPosition: Double { max(position, 0) }

    init() {}

    init(dict: [String: Any]) {
        seriesId = dict["seriesId"] as? String ?? ""
        title = dict["title"] as? String ?? "短剧"
        cover = dict["cover"] as? String ?? ""
        episodes = HongguoSyncLogic.intValue(dict["episodes"])
        episodeId = dict["episodeId"] as? String ?? ""
        vidIndex = HongguoSyncLogic.intValue(dict["vidIndex"])
        position = HongguoSyncLogic.doubleValue(dict["position"])
        duration = HongguoSyncLogic.doubleValue(dict["duration"])
        updatedAtMs = HongguoSyncLogic.int64Value(dict["updatedAtMs"])
    }
}

struct HongguoCloudFavorite: Equatable, Sendable {
    var seriesId = ""
    var title = "短剧"
    var cover = ""
    var episodes = 0
    var collectedAtMs: Int64 = 0

    var dramaID: String { "hongguo:\(seriesId)" }

    init() {}

    init(dict: [String: Any]) {
        seriesId = dict["seriesId"] as? String ?? ""
        title = dict["title"] as? String ?? "短剧"
        cover = dict["cover"] as? String ?? ""
        episodes = HongguoSyncLogic.intValue(dict["episodes"])
        collectedAtMs = HongguoSyncLogic.int64Value(dict["collectedAtMs"])
    }
}

struct HongguoCloudReservation: Equatable, Sendable {
    var seriesId = ""
    var title = "短剧"
    var cover = ""
    var episodes = 0
    var upcoming = false
    /// 待上线时是上线日期文案（如「12月30日上线」），已上线时为热度文案。
    var heat = ""

    var dramaID: String { "hongguo:\(seriesId)" }
    var caption: String {
        if upcoming { return heat.isEmpty ? "待上线" : heat }
        return episodes > 0 ? "已上线 · 共 \(episodes) 集" : "已上线"
    }

    init() {}

    init(dict: [String: Any]) {
        seriesId = dict["seriesId"] as? String ?? ""
        title = dict["title"] as? String ?? "短剧"
        cover = dict["cover"] as? String ?? ""
        episodes = HongguoSyncLogic.intValue(dict["episodes"])
        upcoming = dict["upcoming"] as? Bool == true
        heat = dict["heat"] as? String ?? ""
    }
}

/// 本地观看记录的纯值快照（合并/补报判断用，不带 Drama）。
struct HongguoLocalHistory: Equatable, Sendable {
    var dramaID: String
    var source: String
    var episode: Int
    var position: Double
    var updatedAtMs: Int64
}

// MARK: - 纯逻辑

enum HongguoSyncLogic {
    static func intValue(_ value: Any?) -> Int {
        if let number = value as? NSNumber { return number.intValue }
        if let text = value as? String, let number = Int(text) { return number }
        return 0
    }

    static func int64Value(_ value: Any?) -> Int64 {
        if let number = value as? NSNumber { return number.int64Value }
        if let text = value as? String, let number = Int64(text) { return number }
        return 0
    }

    static func doubleValue(_ value: Any?) -> Double {
        if let number = value as? NSNumber { return number.doubleValue }
        if let text = value as? String, let number = Double(text) { return number }
        return 0
    }

    /// 从分集 ID 取红果 vid：Episode.id 是复合 ID `hongguo:<seriesID>:<vid>`，
    /// 也兼容纯数字 vid；取最后一段并校验，取不到返回 nil。
    /// （guoapp2 1.0.45 的坑：拿纯数字正则校验复合 ID，进度上报被静默跳过。）
    static func vid(fromEpisodeID episodeID: String) -> String? {
        let text = episodeID.trimmingCharacters(in: .whitespaces)
        let vid = text.contains(":") ? String(text.split(separator: ":").last ?? "") : text
        guard (1...30).contains(vid.count),
              vid.allSatisfy({ $0.isNumber && $0.isASCII }),
              vid.contains(where: { $0 != "0" })
        else { return nil }
        return vid
    }

    /// 红果剧的 seriesId：drama.id 是 `hongguo:<seriesId>`；非红果源返回 nil。
    static func seriesID(dramaID: String, source: String) -> String? {
        guard source == "hongguo", dramaID.hasPrefix("hongguo:") else { return nil }
        let seriesId = String(dramaID.dropFirst("hongguo:".count))
        return seriesId.isEmpty ? nil : seriesId
    }

    /// 云端历史合并判断：返回真正要并入本地的云端条目。
    /// 墓碑（本地删过）不早于云端更新时间时不复活；本地同剧已有更新的记录时不覆盖。
    static func historyToMerge(
        cloud: [HongguoCloudHistoryItem],
        local: [HongguoLocalHistory],
        hidden: [String: Int64]
    ) -> [HongguoCloudHistoryItem] {
        var localLatest: [String: Int64] = [:]
        for entry in local {
            localLatest[entry.dramaID] = max(localLatest[entry.dramaID] ?? 0, entry.updatedAtMs)
        }
        return cloud.filter { item in
            if let tombstone = hidden[item.dramaID], item.updatedAtMs <= tombstone { return false }
            if let latest = localLatest[item.dramaID], latest >= item.updatedAtMs { return false }
            return true
        }
    }

    /// 合并后仍要保留的墓碑：云端条目比墓碑新时墓碑失效（条目复活并清墓碑）。
    static func survivingTombstones(
        cloud: [HongguoCloudHistoryItem],
        hidden: [String: Int64]
    ) -> [String: Int64] {
        var result = hidden
        for item in cloud {
            if let tombstone = result[item.dramaID], item.updatedAtMs > tombstone {
                result.removeValue(forKey: item.dramaID)
            }
        }
        return result
    }

    /// 存量进度补报筛选：本地红果历史比云端同剧更新且集号/位置更靠前，
    /// 或云端没有这部剧的，补报上云（墓碑条目不补）。每部剧只取最新一条，
    /// 按更新时间倒序，最多 20 条。
    static func backfillCandidates(
        local: [HongguoLocalHistory],
        cloud: [HongguoCloudHistoryItem],
        hidden: [String: Int64]
    ) -> [HongguoLocalHistory] {
        let cloudBySeries = Dictionary(cloud.map { ($0.seriesId, $0) }, uniquingKeysWith: { first, _ in first })
        var latestByDrama: [String: HongguoLocalHistory] = [:]
        for entry in local where entry.updatedAtMs > (latestByDrama[entry.dramaID]?.updatedAtMs ?? 0) {
            latestByDrama[entry.dramaID] = entry
        }
        var candidates: [HongguoLocalHistory] = []
        for entry in latestByDrama.values {
            guard let seriesId = seriesID(dramaID: entry.dramaID, source: entry.source),
                  hidden[entry.dramaID] == nil, entry.episode >= 1
            else { continue }
            guard let remote = cloudBySeries[seriesId] else {
                candidates.append(entry)
                continue
            }
            let ahead = entry.episode > remote.episode
                || (entry.episode == remote.episode && entry.position > remote.position + 1)
            if entry.updatedAtMs > remote.updatedAtMs && ahead {
                candidates.append(entry)
            }
        }
        return Array(candidates.sorted { $0.updatedAtMs > $1.updatedAtMs }.prefix(20))
    }

    /// 本地追剧里红果源、云端收藏没有的 seriesId（登录/刷新时批量推云端）。
    static func favoritesToPush(
        localFollows: [(dramaID: String, source: String)],
        cloud: [HongguoCloudFavorite]
    ) -> [String] {
        let cloudIDs = Set(cloud.map(\.seriesId))
        return localFollows.compactMap { follow in
            guard let seriesId = seriesID(dramaID: follow.dramaID, source: follow.source),
                  !cloudIDs.contains(seriesId)
            else { return nil }
            return seriesId
        }
    }

    /// 云端独有收藏（本地没追的）：按收藏时间倒序并入合并列表后面；
    /// 没有收藏时间的保持云端列表顺序（稳定排序）。
    static func cloudOnlyFavorites(
        cloud: [HongguoCloudFavorite],
        localDramaIDs: Set<String>
    ) -> [HongguoCloudFavorite] {
        cloud
            .filter { !localDramaIDs.contains($0.dramaID) }
            .enumerated()
            .sorted { lhs, rhs in
                if lhs.element.collectedAtMs != rhs.element.collectedAtMs {
                    return lhs.element.collectedAtMs > rhs.element.collectedAtMs
                }
                return lhs.offset < rhs.offset
            }
            .map(\.element)
    }

    /// 进度上报节流：同一集 30 秒内只报一次，换集立刻报，flush 补报最终位置。
    static func shouldReportProgress(
        key: String,
        lastKey: String,
        secondsSinceLast: TimeInterval,
        flush: Bool
    ) -> Bool {
        if flush || key != lastKey { return true }
        return secondsSinceLast >= 30
    }
}

// MARK: - 手机号登录区号与校验（与 Go 核心 fork/core/hongguo_account.go 对齐）

struct HongguoPhoneCountry: Equatable, Hashable, Identifiable, Sendable {
    let code: String
    let name: String
    let minLength: Int
    let maxLength: Int

    var id: String { code }
    var optionLabel: String { "\(name)  \(code)" }

    /// 红果官方登录页支持的 14 个国家/地区（默认第一项中国大陆 +86）。
    static let presets: [HongguoPhoneCountry] = [
        HongguoPhoneCountry(code: "+86", name: "中国大陆", minLength: 11, maxLength: 11),
        HongguoPhoneCountry(code: "+852", name: "中国香港", minLength: 8, maxLength: 8),
        HongguoPhoneCountry(code: "+853", name: "中国澳门", minLength: 8, maxLength: 8),
        HongguoPhoneCountry(code: "+886", name: "中国台湾", minLength: 9, maxLength: 10),
        HongguoPhoneCountry(code: "+60", name: "马来西亚", minLength: 9, maxLength: 10),
        HongguoPhoneCountry(code: "+65", name: "新加坡", minLength: 8, maxLength: 8),
        HongguoPhoneCountry(code: "+62", name: "印度尼西亚", minLength: 10, maxLength: 13),
        HongguoPhoneCountry(code: "+95", name: "缅甸", minLength: 9, maxLength: 10),
        HongguoPhoneCountry(code: "+63", name: "菲律宾", minLength: 7, maxLength: 10),
        HongguoPhoneCountry(code: "+84", name: "越南", minLength: 9, maxLength: 10),
        HongguoPhoneCountry(code: "+855", name: "柬埔寨", minLength: 8, maxLength: 9),
        HongguoPhoneCountry(code: "+81", name: "日本", minLength: 9, maxLength: 11),
        HongguoPhoneCountry(code: "+82", name: "韩国", minLength: 8, maxLength: 11),
        HongguoPhoneCountry(code: "+971", name: "阿联酋", minLength: 9, maxLength: 9),
    ]
}

enum HongguoPhoneValidationError: LocalizedError, Equatable, Sendable {
    case invalidCountryCode
    case invalidMainlandPhone
    case invalidCountryPhone(String)
    case invalidPhone

    var errorDescription: String? {
        switch self {
        case .invalidCountryCode:
            return "请输入正确的国家/地区区号"
        case .invalidMainlandPhone:
            return "请输入正确的 11 位手机号"
        case .invalidCountryPhone(let name):
            return "请输入正确的\(name)手机号"
        case .invalidPhone:
            return "请输入正确的手机号"
        }
    }
}

enum HongguoPhoneLogic {
    static let defaultCountryCode = "+86"
    static let customCountryOption = "custom"

    static func digitsOnly(_ raw: String) -> String {
        raw.filter { $0.isASCII && $0.isNumber }
    }

    static func normalizeCountryCode(_ raw: String) -> String? {
        let digits = digitsOnly(raw)
        // ITU-T E.164 国家/地区区号为 1–3 位且首位非 0；同时拒绝与已有预设区号冲突的假前缀（如 +860 / +810）。
        guard let first = digits.first, first != "0", (1...3).contains(digits.count) else {
            return nil
        }
        let code = "+\(digits)"
        if HongguoPhoneCountry.presets.contains(where: { code != $0.code && (code.hasPrefix($0.code) || $0.code.hasPrefix(code)) }) {
            return nil
        }
        return code
    }

    static func country(forCode code: String) -> HongguoPhoneCountry? {
        HongguoPhoneCountry.presets.first { $0.code == code }
    }

    static func placeholder(forCode code: String) -> String {
        guard let country = country(forCode: code) else {
            return "手机号（不含区号）"
        }
        if country.minLength == country.maxLength {
            return "\(country.minLength) 位手机号"
        }
        return "\(country.minLength)–\(country.maxLength) 位手机号"
    }

    /// 校验区号与本地号码并合成紧凑 E.164（非 +86 保留本地号前导零）。
    static func validate(countryCode: String, rawLocal: String) -> Result<String, HongguoPhoneValidationError> {
        guard let code = normalizeCountryCode(countryCode) else {
            return .failure(.invalidCountryCode)
        }
        let local = digitsOnly(rawLocal)
        let totalDigits = (code.count - 1) + local.count
        if code == defaultCountryCode {
            let chars = Array(local)
            guard chars.count == 11, chars[0] == "1", chars[1] >= "3", chars[1] <= "9" else {
                return .failure(.invalidMainlandPhone)
            }
            return .success(code + local)
        }
        if let preset = country(forCode: code) {
            guard (preset.minLength...preset.maxLength).contains(local.count), totalDigits <= 15 else {
                return .failure(.invalidCountryPhone(preset.name))
            }
            return .success(code + local)
        }
        guard (5...14).contains(local.count), (7...15).contains(totalDigits) else {
            return .failure(.invalidPhone)
        }
        return .success(code + local)
    }

    static func isValidCode(_ raw: String) -> Bool {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        return (4...8).contains(trimmed.count) && trimmed.allSatisfy { $0.isASCII && $0.isNumber }
    }

    static func isCaptchaError(_ message: String) -> Bool {
        message.contains("错误码 1105")
            || message.contains("错误码 1108")
            || message.contains("人机验证")
            || message.contains("滑块")
    }

    static func displayNumber(countryCode: String, rawLocal: String) -> String {
        let code = normalizeCountryCode(countryCode) ?? defaultCountryCode
        let local = digitsOnly(rawLocal)
        return local.isEmpty ? code : "\(code) \(local)"
    }
}
