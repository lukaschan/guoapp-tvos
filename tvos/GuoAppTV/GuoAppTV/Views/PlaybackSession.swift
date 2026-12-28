import Foundation

/// 一次看剧的分集逻辑：起播、换集、播完自动下一集、失败换线路、预取下一集、落盘进度、退出时释放会话。
/// 全屏播放页与推荐页的 hero 共用；控件、焦点、弹窗等界面留在各自的视图里。
/// （从 PlayerView 原样搬来，规则判断见 PlaybackRules。）
@MainActor
final class PlaybackSession: ObservableObject {
    let drama: Drama
    let episodes: [Episode]
    let controller: PlayerController
    private let store: Store

    @Published private(set) var currentIndex: Int
    @Published private(set) var plan: PlaybackPlan?
    /// 出错时停掉句柄：恢复屏保（避免错误页常亮），重试时照常 load() → play()。
    @Published private(set) var error: String? {
        didSet {
            if error != nil { controller.halt() }
        }
    }

    /// 每次落盘进度前调用（参数为播放位置）；推荐页 hero 换成「真正看满 30 秒」的门槛。
    var saveGate: (Double) -> Bool = { _ in true }
    /// 最后一集播完（或关了自动连播）时调用；全屏播放页传 dismiss。
    var onReachedEnd: (() -> Void)?
    /// 是否允许弹幕（再与设置里的开关相与）；推荐页 hero 的小画面不放弹幕。
    var allowsDanmaku = true

    /// 当前播放位置：已出画面时取播放器的进度，否则是本集的起播位置（转到全屏播放时用）。
    var currentPosition: Double {
        controller.progress.duration > 0 ? controller.progress.position : startPosition
    }

    private var startPosition: Double
    private var lastSavedPosition = -1.0
    /// 下一集预取好的播放计划（还剩 60 秒时后台解析好，切集时直接用）。
    /// 当前这集的播放地址是在本机播放服务的第几代时拿到的（见 GatewayGeneration）。
    private var planGeneration = GatewayGeneration()
    private var prefetchedPlan: PlaybackPlan?
    private var prefetchedGeneration = GatewayGeneration()
    /// 预取针对的分集下标（成功或失败都记录，避免失败后反复重试刷接口）。
    private var prefetchedIndex: Int?
    private var prefetchTask: Task<Void, Never>?
    /// 下一集媒体预热（拉播放列表与首个分片，让 CDN 边缘与代理连接先热起来）。
    private var warmTask: Task<Void, Never>?
    /// 当前这次换集 / 重试的加载：新的加载开始或停止时取消旧的，
    /// 只让最后一次加载起播（load() 在解析返回后检查取消）。
    private var loadTask: Task<Void, Never>?

    init(drama: Drama, episodes: [Episode], startIndex: Int, startPosition: Double, store: Store, controller: PlayerController) {
        self.drama = drama
        self.episodes = episodes
        self.store = store
        self.controller = controller
        self.currentIndex = startIndex
        self.startPosition = startPosition
    }

    // MARK: - 偏好（与设置页的 @AppStorage 同键同默认值，调用时读取）

    private var autoAdvance: Bool { Self.preference("autoAdvance", default: true) }
    private var danmakuEnabled: Bool { allowsDanmaku && Self.preference("danmakuEnabled", default: true) }
    private var preferredQuality: Int { Self.preference("preferredQuality", default: 0) }
    private var playbackSpeed: Double { Self.preference("playbackSpeed", default: 1.0) }
    private var videoEnhancement: Bool { Self.preference("videoEnhancement", default: false) }

    private static func preference<Value>(_ key: String, default fallback: Value) -> Value {
        UserDefaults.standard.object(forKey: key) as? Value ?? fallback
    }

    // MARK: - 起播 / 换集

    func start() {
        startLoad()
    }

    func retry() {
        startLoad()
    }

    /// 播放中选集：与详情页点分集一致，从头播放。先存好旧集进度并卸下旧集
    /// （保留句柄，切集时复用）；预取若不是为新位置（本集或下一集）准备的，
    /// 释放掉，避免用到过期地址。
    func playEpisode(at index: Int) {
        guard index != currentIndex, episodes.indices.contains(index) else { return }
        saveProgress(flush: true)
        controller.unload()
        if !PlaybackRules.keepsPrefetch(prefetchedIndex: prefetchedIndex, target: index) {
            if let stale = prefetchedPlan {
                Task { try? await CoreClient.shared.release(session: stale.session) }
            }
            prefetchedPlan = nil
            prefetchedIndex = nil
            warmTask?.cancel()
            warmTask = nil
        }
        currentIndex = index
        startPosition = 0
        lastSavedPosition = -1
        startLoad()
    }

    /// 离开播放：存好进度、销毁句柄、取消加载与预取，释放核心里的播放会话。
    func stop() {
        saveProgress(flush: true)
        controller.stop()
        prefetchTask?.cancel()
        prefetchTask = nil
        warmTask?.cancel()
        warmTask = nil
        loadTask?.cancel()
        loadTask = nil
        let sessions = [plan?.session, prefetchedPlan?.session].compactMap { $0 }
        prefetchedPlan = nil
        prefetchedIndex = nil
        Task {
            for session in sessions {
                try? await CoreClient.shared.release(session: session)
            }
        }
    }

    private func startLoad() {
        loadTask?.cancel()
        loadTask = Task { await load() }
    }

    private func load() async {
        guard currentIndex < episodes.count else {
            onReachedEnd?()
            return
        }
        error = nil
        let episode = episodes[currentIndex]
        // 优先用预取好的计划（上一集还剩 60 秒时已后台解析好），
        // 切集时免去再等解析地址，是衔接卡顿的主因之一。
        if prefetchedIndex == currentIndex {
            // 预取还在路上（解析慢于本集剩余时长）：等它回来再用，不要另起一次解析——
            // 核心里新的播放请求会取消进行中的那个（见 CoreRoute），重发等于把等待再算一遍。
            if prefetchedPlan == nil, let inFlight = prefetchTask {
                await inFlight.value
                guard !Task.isCancelled else { return }
            }
            let cached = prefetchedPlan
            prefetchedPlan = nil
            prefetchedIndex = nil
            warmTask?.cancel()
            warmTask = nil
            if let cached {
                plan = cached
                planGeneration = prefetchedGeneration
                controller.play(plan: cached, start: startPosition, danmakuEnabled: danmakuEnabled, speed: playbackSpeed, enhancement: videoEnhancement)
                return
            }
            // 预取失败过：直接走正常解析（不重试预取）。
        }
        do {
            let resolved = try await CoreClient.shared.resolve(
                drama: drama, episode: episode, quality: preferredQuality
            )
            let generation = await CoreClient.shared.gatewayGeneration
            guard !Task.isCancelled else { return }
            plan = resolved
            planGeneration = generation
            controller.play(plan: resolved, start: startPosition, danmakuEnabled: danmakuEnabled, speed: playbackSpeed, enhancement: videoEnhancement)
        } catch {
            guard !Task.isCancelled else { return }
            DiagnosticLog.record("resolve failed: \(error.localizedDescription)")
            self.error = error.localizedDescription
        }
    }

    /// 播放器报失败时记下原因：mpv 的错误、本机播放服务还在不在、它对这个地址回了什么
    /// （连不上 = 服务没了；502 之类 = 服务在、取不到片源）。
    private func recordFailure(of plan: PlaybackPlan) {
        let playerError = controller.lastError
        let address = plan.url
        Task.detached(priority: .utility) {
            var detail = "direct address"
            if let endpoint = GatewayEndpoint(planURL: address) {
                let path = URLComponents(string: address)?.percentEncodedPath ?? "/"
                detail = "gateway \(endpoint.host):\(endpoint.port) -> \(endpoint.statusLine(path: path))"
            }
            DiagnosticLog.record("playback failed: mpv \"\(playerError)\"; \(detail)")
        }
    }

    // MARK: - 播放器事件

    func handleEnded() {
        if autoAdvance, currentIndex + 1 < episodes.count {
            currentIndex += 1
            startPosition = 0
            lastSavedPosition = -1
            startLoad()
        } else {
            onReachedEnd?()
        }
    }

    func handleFailed() async {
        guard let plan else { return }
        recordFailure(of: plan)
        // App 挂起期间系统回收了核心的本机播放服务（见 GatewayGeneration）：这个地址是在那之前拿到的，
        // 连不上不是片源的问题。让核心恢复服务，从刚才的位置重新起播，不显示「播放失败」。
        await CoreClient.shared.reviveGateway()
        let generation = await CoreClient.shared.gatewayGeneration
        guard self.plan?.session == plan.session else { return }
        if generation != planGeneration {
            DiagnosticLog.record("playback restarted: the gateway was lost since this episode started")
            let position = controller.progress.position
            if position > 0 { startPosition = position }
            Task { try? await CoreClient.shared.release(session: plan.session) }
            startLoad()
            return
        }
        if plan.hasAlternative {
            do {
                let next = try await CoreClient.shared.fallback(plan: plan)
                self.plan = next
                controller.play(plan: next, start: 0, danmakuEnabled: danmakuEnabled, speed: playbackSpeed, enhancement: videoEnhancement)
            } catch {
                self.error = error.localizedDescription
            }
        } else {
            let detail = controller.lastError.isEmpty ? controller.debugInfo : controller.lastError
            self.error = detail.isEmpty ? "播放失败，请返回重试" : "播放失败，请返回重试（\(detail)）"
        }
    }

    func handleProgress(position: Double, duration: Double) {
        guard position > 0, duration > 0 else { return }
        maybePrefetchNext(position: position, duration: duration)
        // 与 Dart 侧一致：约每 5 秒落一次进度，避免频繁写盘。
        guard PlaybackRules.shouldSaveProgress(position: position, lastSaved: lastSavedPosition) else { return }
        lastSavedPosition = position
        saveProgress(position: position, duration: duration)
    }

    /// 当前集还剩 60 秒时，后台解析下一集播放地址（预取），解析成功再预热媒体通道。
    /// 切集时直接用预取好的计划，免去再等解析地址。
    private func maybePrefetchNext(position: Double, duration: Double) {
        guard let nextIndex = PlaybackRules.prefetchIndex(
            position: position,
            duration: duration,
            currentIndex: currentIndex,
            episodeCount: episodes.count,
            prefetchedIndex: prefetchedIndex,
            prefetchInFlight: prefetchTask != nil
        ) else { return }
        prefetchedIndex = nextIndex
        let episode = episodes[nextIndex]
        prefetchTask = Task {
            defer { prefetchTask = nil }
            guard let plan = try? await CoreClient.shared.resolve(
                drama: drama, episode: episode, quality: preferredQuality
            ) else { return }
            let generation = await CoreClient.shared.gatewayGeneration
            // 解析完成时若用户已不在触发那集（已切走/已退出），
            // 预取的计划用不上，释放其会话避免泄漏；
            // 若已经自动切到这一集（load() 在等这份计划），同样算命中。
            guard !Task.isCancelled, currentIndex + 1 == nextIndex || currentIndex == nextIndex else {
                try? await CoreClient.shared.release(session: plan.session)
                return
            }
            prefetchedGeneration = generation
            prefetchedPlan = plan
            warmUpNextMedia(plan: plan)
        }
    }

    /// flush：换集/退出时补报最终位置给红果（不受 30 秒节流限制）。
    func saveProgress(position: Double? = nil, duration: Double? = nil, flush: Bool = false) {
        guard currentIndex < episodes.count else { return }
        let position = position ?? controller.progress.position
        let duration = duration ?? controller.progress.duration
        guard position > 0, duration > 0, saveGate(position) else { return }
        let episode = episodes[currentIndex]
        store.saveProgress(WatchProgress(
            drama: drama,
            episode: episode.number,
            episodeTitle: episode.title,
            position: position,
            duration: duration,
            updatedAt: Date()
        ))
        // 红果进度写回（未登录/非红果源时 HongguoSync 内部直接跳过）。
        HongguoSync.current?.reportProgress(
            drama: drama, episode: episode, positionSeconds: position, flush: flush
        )
    }

    // MARK: - 下一集媒体预热

    /// 预取解析成功后，把下一集的媒体通道先热起来：HLS 拉一遍播放列表并取首个分片的
    /// 前 128KB，直链文件取最前面 2 字节。目的不是替播放器下载数据（播放器打开文件
    /// 仍走自己的连接），而是让 DNS、CDN 边缘缓存（首分片回源）与本地代理的上游连接
    /// 提前就绪，削掉切集打开文件时最冷的那一段。全程尽力而为，失败静默放弃。
    private func warmUpNextMedia(plan: PlaybackPlan) {
        warmTask?.cancel()
        let urlString = plan.url
        let headers = plan.local ? [:] : plan.headers
        warmTask = Task.detached {
            await Self.warmMedia(urlString: urlString, headers: headers)
        }
    }

    nonisolated private static func warmMedia(urlString: String, headers: [String: String]) async {
        guard let url = URL(string: urlString) else { return }
        func request(_ target: URL, range: String?) -> URLRequest {
            var req = URLRequest(url: target, timeoutInterval: 15)
            for (key, value) in headers { req.setValue(value, forHTTPHeaderField: key) }
            if let range { req.setValue(range, forHTTPHeaderField: "Range") }
            return req
        }
        do {
            if urlString.contains(".m3u8") {
                var playlistURL = url
                // 主列表 → 变体列表 → 媒体列表，最多跟两层。
                for _ in 0..<2 {
                    let (data, _) = try await URLSession.shared.data(for: request(playlistURL, range: nil))
                    guard let text = String(data: data, encoding: .utf8) else { return }
                    let firstURI = text.split(separator: "\n")
                        .map { $0.trimmingCharacters(in: .whitespaces) }
                        .first { !$0.isEmpty && !$0.hasPrefix("#") }
                    guard let firstURI, let next = URL(string: firstURI, relativeTo: playlistURL)?.absoluteURL else { return }
                    if text.contains("#EXT-X-STREAM-INF") {
                        playlistURL = next
                        continue
                    }
                    _ = try? await URLSession.shared.data(for: request(next, range: "bytes=0-131071"))
                    return
                }
            } else {
                _ = try? await URLSession.shared.data(for: request(url, range: "bytes=0-1"))
            }
        } catch {
            // 预热失败不影响播放，静默放弃。
        }
    }
}
