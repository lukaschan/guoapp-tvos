import Foundation
import SwiftUI

// MARK: - 应用状态

@MainActor
final class AppState: ObservableObject {
    @Published var initialized = false
    @Published var initializeError: String?
    @Published var allSources = false
    @Published var selectedSource = "hongguo"

    /// 启动本地核心；已初始化时直接返回。失败时保留错误文案供界面重试。
    func bootstrap() async {
        guard !initialized else { return }
        initializeError = nil
        do {
            allSources = try await CoreClient.shared.initialize()
            if !SourceSite.available(allSources: allSources).contains(where: { $0.id == selectedSource }) {
                selectedSource = "hongguo"
            }
            initialized = true
        } catch {
            initializeError = error.localizedDescription
        }
    }
}

// MARK: - 追剧 / 观看进度（本地持久化）

struct WatchProgress: Codable, Equatable {
    var drama: Drama
    var episode: Int
    var episodeTitle: String
    var position: Double
    var duration: Double
    var updatedAt: Date

    var episodeKey: String { "\(drama.id)#\(episode)" }
}

struct FollowedDrama: Codable, Equatable {
    var drama: Drama
    var followedAt: Date
    /// 追剧更新（FollowUpdate）：用户已知的集数；nil 表示还没有基准（第一次检查时设）。
    /// 以下三个字段都是可选的：第四阶段之前存下的追剧照样能读出来。
    var knownEpisodes: Int?
    /// 最近一次检查（核心 followCheck）看到的集数。
    var latestEpisodes: Int?
    var checkedAt: Date?
}

private struct PersistedState: Codable {
    var follows: [FollowedDrama] = []
    var progress: [WatchProgress] = []
    /// 红果观看记录墓碑：drama.id → 本地删除时间（毫秒）。可选字段，
    /// 旧版本存下的数据没有这一项，照样能读出来（合成 Codable 对可选字段不要求存在）。
    var hongguoHiddenHistory: [String: Int64]?
}

@MainActor
final class Store: ObservableObject {
    @Published private(set) var follows: [FollowedDrama] = []
    @Published private(set) var progress: [WatchProgress] = []
    /// 本地删过的红果观看记录：云端合并时不复活（云端更新时间比墓碑新时才复活）。
    @Published private(set) var hongguoHiddenHistory: [String: Int64] = [:]

    /// 追剧开关变更后回调（红果云端收藏写回挂在这里，HongguoSync 设置）；
    /// added 为变更后的追剧状态。所有追剧入口都走 toggleFollow，
    /// 所以这一处回调就覆盖全部入口。
    var onFollowChanged: (@MainActor (Drama, Bool) -> Void)?

    private let file: URL

    init() {
        // 与核心目录同理：tvOS 真机上 Application Support 只读，
        // 追剧与进度存在 Caches，系统可能在存储不足时回收。
        let directory = FileManager.default.urls(
            for: .cachesDirectory, in: .userDomainMask
        ).first ?? FileManager.default.temporaryDirectory
        file = directory.appendingPathComponent("tv-state.json")
        load()
    }

    private func load() {
        guard let data = try? Data(contentsOf: file) else { return }
        guard let state = try? JSONDecoder().decode(PersistedState.self, from: data) else { return }
        follows = state.follows
        progress = state.progress
        hongguoHiddenHistory = state.hongguoHiddenHistory ?? [:]
    }

    private func persist() {
        let state = PersistedState(
            follows: follows, progress: progress, hongguoHiddenHistory: hongguoHiddenHistory
        )
        guard let data = try? JSONEncoder().encode(state) else { return }
        try? data.write(to: file, options: .atomic)
    }

    // MARK: - 追剧更新

    /// 记下一次检查的结果（基准规则见 FollowUpdate.afterCheck）。
    /// releaseStatus：检查带回的完结状态（有就记下，已完结的剧以后不再自动检查）。
    func recordCheck(dramaID: String, latestEpisodes: Int, releaseStatus: String = "", at date: Date) {
        guard let index = follows.firstIndex(where: { $0.drama.id == dramaID }) else { return }
        if !releaseStatus.isEmpty { follows[index].drama.releaseStatus = releaseStatus }
        let counts = FollowUpdate.afterCheck(known: follows[index].knownEpisodes, latest: latestEpisodes)
        follows[index].knownEpisodes = counts.known
        follows[index].latestEpisodes = counts.latest
        follows[index].checkedAt = date
        persist()
    }

    /// 用户自己打开或播放了这部剧：已知集数追平，角标消失。
    func acknowledgeUpdate(dramaID: String) {
        guard let index = follows.firstIndex(where: { $0.drama.id == dramaID }),
              let latest = follows[index].latestEpisodes,
              FollowUpdate.hasUpdate(known: follows[index].knownEpisodes, latest: latest)
        else { return }
        follows[index].knownEpisodes = latest
        persist()
    }

    /// 这部剧有更新时的角标（「更新至 N 集」），否则 nil。
    func updateBadge(for dramaID: String) -> String? {
        guard let follow = follows.first(where: { $0.drama.id == dramaID }),
              FollowUpdate.hasUpdate(known: follow.knownEpisodes, latest: follow.latestEpisodes),
              let latest = follow.latestEpisodes
        else { return nil }
        return FollowUpdate.badge(latest: latest)
    }

    var updatedFollowCount: Int {
        follows.filter { FollowUpdate.hasUpdate(known: $0.knownEpisodes, latest: $0.latestEpisodes) }.count
    }

    func isFollowing(_ drama: Drama) -> Bool {
        follows.contains { $0.drama.id == drama.id }
    }

    /// knownEpisodes：在详情页追剧时传详情里的分集数（与 followCheck 返回的是同一种计数），
    /// 作为追剧更新的基准；其它地方追剧不传，由第一次检查设基准。
    func toggleFollow(_ drama: Drama, knownEpisodes: Int? = nil) {
        let added: Bool
        if let index = follows.firstIndex(where: { $0.drama.id == drama.id }) {
            follows.remove(at: index)
            added = false
        } else {
            let known = knownEpisodes.flatMap { $0 > 0 ? $0 : nil }
            follows.insert(FollowedDrama(drama: drama, followedAt: Date(), knownEpisodes: known), at: 0)
            added = true
        }
        persist()
        onFollowChanged?(drama, added)
    }

    /// 某部剧的最新观看进度（任意分集）。
    func latestProgress(for dramaId: String) -> WatchProgress? {
        progress.filter { $0.drama.id == dramaId }.max { $0.updatedAt < $1.updatedAt }
    }

    /// 最近观看：每部剧只保留最新一条进度，按观看时间倒序。
    /// 与 iOS 端 history 行为一致（按 drama 去重、按 updatedAt 倒序）。
    var recentHistory: [WatchProgress] {
        var latest: [String: WatchProgress] = [:]
        for entry in progress {
            if let old = latest[entry.drama.id] {
                if entry.updatedAt > old.updatedAt { latest[entry.drama.id] = entry }
            } else {
                latest[entry.drama.id] = entry
            }
        }
        return latest.values.sorted { $0.updatedAt > $1.updatedAt }
    }

    func progress(for dramaId: String, episode: Int) -> WatchProgress? {
        progress.first { $0.drama.id == dramaId && $0.episode == episode }
    }

    func saveProgress(_ entry: WatchProgress) {
        if let index = progress.firstIndex(where: { $0.episodeKey == entry.episodeKey }) {
            progress[index] = entry
        } else {
            progress.append(entry)
        }
        // 本地又播了这部剧：墓碑失效，云端记录可以正常合并回来。
        hongguoHiddenHistory.removeValue(forKey: entry.drama.id)
        // 只保留最近 500 条进度，避免文件无限增长。
        if progress.count > 500 {
            progress = Array(progress.sorted { $0.updatedAt > $1.updatedAt }.prefix(500))
        }
        persist()
    }

    /// 清除全部观看记录：「继续观看」清空，追剧列表不受影响。
    /// 红果剧写墓碑，免得下次同步又被云端历史合并回来。
    func clearHistory() {
        let now = Int64(Date().timeIntervalSince1970 * 1000)
        for entry in progress where HongguoSyncLogic.seriesID(dramaID: entry.drama.id, source: entry.drama.source) != nil {
            hongguoHiddenHistory[entry.drama.id] = now
        }
        progress.removeAll()
        persist()
    }

    /// 删除某部剧的全部观看记录（最近观看里该剧的整条记录）。
    func deleteHistory(for drama: Drama) {
        if HongguoSyncLogic.seriesID(dramaID: drama.id, source: drama.source) != nil {
            hongguoHiddenHistory[drama.id] = Int64(Date().timeIntervalSince1970 * 1000)
        }
        progress.removeAll { $0.drama.id == drama.id }
        persist()
    }

    // MARK: - 红果云端历史合并

    /// 本地观看记录的纯值快照（同步合并/补报判断用）。
    var localHistorySnapshot: [HongguoLocalHistory] {
        progress.map {
            HongguoLocalHistory(
                dramaID: $0.drama.id, source: $0.drama.source, episode: $0.episode,
                position: $0.position,
                updatedAtMs: Int64($0.updatedAt.timeIntervalSince1970 * 1000)
            )
        }
    }

    /// 把云端观看历史并入继续观看：新者胜，本地删过的（墓碑）不复活，
    /// 云端比墓碑新时复活并清墓碑。本地已有这部剧时保留本地的剧信息
    /// （封面/集数更全），只更新集号、位置与时间。返回并入条数。
    @discardableResult
    func mergeCloudHistory(_ allItems: [HongguoCloudHistoryItem]) -> Int {
        // 与 guoapp2 一致：云端历史最多并入最近 300 条。
        let items = Array(allItems.sorted { $0.updatedAtMs > $1.updatedAtMs }.prefix(300))
        let toMerge = HongguoSyncLogic.historyToMerge(
            cloud: items, local: localHistorySnapshot, hidden: hongguoHiddenHistory
        )
        let surviving = HongguoSyncLogic.survivingTombstones(cloud: items, hidden: hongguoHiddenHistory)
        guard !toMerge.isEmpty || surviving != hongguoHiddenHistory else { return 0 }
        hongguoHiddenHistory = surviving
        for item in toMerge {
            let existing = latestProgress(for: item.dramaID)
            var drama = existing?.drama ?? Drama(cloudSeriesId: item.seriesId, title: item.title, cover: item.cover, episodes: item.episodes)
            if drama.episodes <= 0 { drama.episodes = item.episodes }
            if drama.cover.isEmpty { drama.cover = item.cover }
            let entry = WatchProgress(
                drama: drama,
                episode: item.episode,
                episodeTitle: "第\(item.episode)集",
                position: item.trustedPosition,
                duration: item.trustedDuration,
                updatedAt: Date(timeIntervalSince1970: Double(item.updatedAtMs) / 1000)
            )
            if let index = progress.firstIndex(where: { $0.episodeKey == entry.episodeKey }) {
                progress[index] = entry
            } else {
                progress.append(entry)
            }
        }
        if progress.count > 500 {
            progress = Array(progress.sorted { $0.updatedAt > $1.updatedAt }.prefix(500))
        }
        persist()
        return toMerge.count
    }
}

extension Drama {
    /// 红果云端条目（收藏/预约/历史）转本地 Drama：id 与本地红果剧同形，
    /// 点开详情、追剧、续播都走现有路径。
    init(cloudSeriesId seriesId: String, title: String, cover: String, episodes: Int) {
        self.init(dict: [
            "id": "hongguo:\(seriesId)",
            "source": "hongguo",
            "sourceId": seriesId,
            "title": title,
            "cover": cover,
            "episodes": episodes,
        ])
    }
}
