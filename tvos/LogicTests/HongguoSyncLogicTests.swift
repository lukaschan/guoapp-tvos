import Foundation
import Testing
@testable import GuoAppLogic

/// 红果账号同步纯逻辑：复合 ID 解析、历史合并/墓碑、存量补报、收藏合并、节流。
struct HongguoSyncLogicTests {
    private func cloudHistory(
        seriesId: String = "100", vidIndex: Int = 9, position: Double = 60,
        duration: Double = 120, updatedAtMs: Int64 = 1_000
    ) -> HongguoCloudHistoryItem {
        var item = HongguoCloudHistoryItem()
        item.seriesId = seriesId
        item.vidIndex = vidIndex
        item.position = position
        item.duration = duration
        item.updatedAtMs = updatedAtMs
        return item
    }

    private func local(
        dramaID: String = "hongguo:100", source: String = "hongguo",
        episode: Int = 12, position: Double = 30, updatedAtMs: Int64 = 2_000
    ) -> HongguoLocalHistory {
        HongguoLocalHistory(
            dramaID: dramaID, source: source, episode: episode,
            position: position, updatedAtMs: updatedAtMs
        )
    }

    @Test func vidParsesCompositeEpisodeID() {
        #expect(HongguoSyncLogic.vid(fromEpisodeID: "hongguo:123456:789012") == "789012")
        #expect(HongguoSyncLogic.vid(fromEpisodeID: "789012") == "789012")
        #expect(HongguoSyncLogic.vid(fromEpisodeID: "hongguo:123456:") == nil)
        #expect(HongguoSyncLogic.vid(fromEpisodeID: "ep-3") == nil)
        #expect(HongguoSyncLogic.vid(fromEpisodeID: "0") == nil)
        #expect(HongguoSyncLogic.vid(fromEpisodeID: "") == nil)
    }

    @Test func seriesIDRequiresHongguoSource() {
        #expect(HongguoSyncLogic.seriesID(dramaID: "hongguo:100", source: "hongguo") == "100")
        #expect(HongguoSyncLogic.seriesID(dramaID: "hongguo:100", source: "yeguo") == nil)
        #expect(HongguoSyncLogic.seriesID(dramaID: "yeguo:100", source: "hongguo") == nil)
    }

    @Test func historyMergeNewerWinsAndTombstoneBlocksResurrection() {
        let cloud = [cloudHistory()]
        // 本地更新：不覆盖。
        #expect(HongguoSyncLogic.historyToMerge(
            cloud: cloud, local: [local(updatedAtMs: 2_000)], hidden: [:]
        ).isEmpty)
        // 本地更旧：云端并入。
        #expect(HongguoSyncLogic.historyToMerge(
            cloud: cloud, local: [local(updatedAtMs: 500)], hidden: [:]
        ).count == 1)
        // 墓碑不早于云端：不复活；墓碑更早：复活且墓碑失效。
        #expect(HongguoSyncLogic.historyToMerge(
            cloud: cloud, local: [], hidden: ["hongguo:100": 1_000]
        ).isEmpty)
        #expect(HongguoSyncLogic.historyToMerge(
            cloud: cloud, local: [], hidden: ["hongguo:100": 999]
        ).count == 1)
        #expect(HongguoSyncLogic.survivingTombstones(
            cloud: cloud, hidden: ["hongguo:100": 999, "hongguo:200": 5]
        ) == ["hongguo:200": 5])
    }

    @Test func cloudHistoryEpisodeAndDurationGuards() {
        #expect(cloudHistory(vidIndex: 0).episode == 1)
        #expect(cloudHistory(duration: 100_000).trustedDuration == 0)
        #expect(cloudHistory(position: 200, duration: 120).trustedDuration == 0)
        #expect(cloudHistory().trustedDuration == 120)
    }

    @Test func backfillPicksLocalAheadOnly() {
        let cloud = [cloudHistory(vidIndex: 9, updatedAtMs: 1_000)]
        // 本地 12 集且更新：补报。
        #expect(HongguoSyncLogic.backfillCandidates(
            local: [local()], cloud: cloud, hidden: [:]
        ).count == 1)
        // 本地更旧：不补。
        #expect(HongguoSyncLogic.backfillCandidates(
            local: [local(updatedAtMs: 500)], cloud: cloud, hidden: [:]
        ).isEmpty)
        // 云端没有、墓碑条目、非红果：分别补 / 不补 / 不补。
        #expect(HongguoSyncLogic.backfillCandidates(
            local: [local()], cloud: [], hidden: [:]
        ).count == 1)
        #expect(HongguoSyncLogic.backfillCandidates(
            local: [local()], cloud: [], hidden: ["hongguo:100": 3_000]
        ).isEmpty)
        #expect(HongguoSyncLogic.backfillCandidates(
            local: [local(dramaID: "yeguo:1", source: "yeguo")], cloud: [], hidden: [:]
        ).isEmpty)
    }

    @Test func favoritesPushAndCloudOnlyOrdering() {
        var older = HongguoCloudFavorite()
        older.seriesId = "1"
        older.collectedAtMs = 100
        var newer = HongguoCloudFavorite()
        newer.seriesId = "2"
        newer.collectedAtMs = 200
        var local = HongguoCloudFavorite()
        local.seriesId = "3"
        local.collectedAtMs = 300

        #expect(HongguoSyncLogic.favoritesToPush(
            localFollows: [("hongguo:3", "hongguo"), ("hongguo:9", "hongguo"), ("yeguo:1", "yeguo")],
            cloud: [older, newer, local]
        ) == ["9"])
        #expect(HongguoSyncLogic.cloudOnlyFavorites(
            cloud: [older, newer, local], localDramaIDs: ["hongguo:3"]
        ).map(\.seriesId) == ["2", "1"])
    }

    @Test func progressReportThrottle() {
        #expect(HongguoSyncLogic.shouldReportProgress(
            key: "1:2", lastKey: "1:2", secondsSinceLast: 10, flush: false
        ) == false)
        #expect(HongguoSyncLogic.shouldReportProgress(
            key: "1:2", lastKey: "1:2", secondsSinceLast: 31, flush: false
        ))
        #expect(HongguoSyncLogic.shouldReportProgress(
            key: "1:3", lastKey: "1:2", secondsSinceLast: 1, flush: false
        ))
        #expect(HongguoSyncLogic.shouldReportProgress(
            key: "1:2", lastKey: "1:2", secondsSinceLast: 1, flush: true
        ))
    }

    @Test func reservationCaption() {
        var upcoming = HongguoCloudReservation()
        upcoming.upcoming = true
        upcoming.heat = "12月30日上线"
        #expect(upcoming.caption == "12月30日上线")
        var online = HongguoCloudReservation()
        online.episodes = 80
        #expect(online.caption == "已上线 · 共 80 集")
    }

    @Test func phoneValidationSupportsMainlandJapanAndCustomCountries() {
        // 默认 +86 严格 11 位 1[3-9] 开头。
        #expect(HongguoPhoneLogic.validate(countryCode: "+86", rawLocal: "138 0013 8000") == .success("+8613800138000"))
        #expect(HongguoPhoneLogic.validate(countryCode: "+86", rawLocal: "12800138000") == .failure(.invalidMainlandPhone))
        #expect(HongguoPhoneLogic.validate(countryCode: "+86", rawLocal: "12345") == .failure(.invalidMainlandPhone))
        // 日本 +81：支持 9–11 位并保留前导 0。
        #expect(HongguoPhoneLogic.validate(countryCode: "+81", rawLocal: "09012345678") == .success("+8109012345678"))
        #expect(HongguoPhoneLogic.validate(countryCode: "+81", rawLocal: "90-1234-5678") == .success("+819012345678"))
        #expect(HongguoPhoneLogic.validate(countryCode: "+81", rawLocal: "12345678") == .failure(.invalidCountryPhone("日本")))
        // 马来西亚 +60 / 香港 +852。
        #expect(HongguoPhoneLogic.validate(countryCode: "+60", rawLocal: "0123456789") == .success("+600123456789"))
        #expect(HongguoPhoneLogic.validate(countryCode: "+852", rawLocal: "61234567") == .success("+85261234567"))
        // 自定义其他国际区号（如 +1）；拒绝超过 3 位或与预设区号前缀冲突的无效区号。
        #expect(HongguoPhoneLogic.validate(countryCode: "1", rawLocal: "4155551234") == .success("+14155551234"))
        #expect(HongguoPhoneLogic.validate(countryCode: "860", rawLocal: "12345678") == .failure(.invalidCountryCode))
        #expect(HongguoPhoneLogic.validate(countryCode: "810", rawLocal: "12345678") == .failure(.invalidCountryCode))
        #expect(HongguoPhoneLogic.validate(countryCode: "8", rawLocal: "12345678") == .failure(.invalidCountryCode))
        #expect(HongguoPhoneLogic.validate(countryCode: "1234", rawLocal: "12345678") == .failure(.invalidCountryCode))
        #expect(HongguoPhoneLogic.validate(countryCode: "", rawLocal: "4155551234") == .failure(.invalidCountryCode))
    }

    @Test func phoneCodeAndCaptchaHelpers() {
        #expect(HongguoPhoneLogic.isValidCode("012345"))
        #expect(HongguoPhoneLogic.isValidCode(" 1234 "))
        #expect(!HongguoPhoneLogic.isValidCode("123"))
        #expect(!HongguoPhoneLogic.isValidCode("12ab"))
        #expect(HongguoPhoneLogic.isCaptchaError("滑动滑块进行验证（错误码 1105）"))
        #expect(HongguoPhoneLogic.isCaptchaError("发送验证码需要人机验证（错误码 1108）"))
        #expect(!HongguoPhoneLogic.isCaptchaError("第 1105 集加载失败"))
        #expect(!HongguoPhoneLogic.isCaptchaError("验证码错误"))
        #expect(HongguoPhoneLogic.displayNumber(countryCode: "+81", rawLocal: "090-1234-5678") == "+81 09012345678")
    }
}
