import SwiftUI

/// 追剧页：账号行 + 自上而下三段「继续观看」→「预约」→「追剧与收藏」。
/// 继续观看即观看历史/播放进度（红果云端历史合并进来）；预约是红果云端预约；
/// 追剧与收藏 = 本地追剧 ∪ 红果云端收藏去重（云端独有带「收藏」角标）。
/// 未登录时本地两段照常显示，预约段与账号行是登录入口。
struct MyListView: View {
    @EnvironmentObject private var store: Store
    @EnvironmentObject private var sync: HongguoSync
    @StateObject private var launcher = PlaybackLauncher()
    /// 必须用 NavigationPath：本栈除 Drama 外还要推 ProducerRoute（详情页出品方）
    /// 与 HongguoLoginRoute（登录红果）两种异构值，同构 [Drama] 路径会让异构
    /// 值链接点了静默无反应（2.68 登录按钮无反应即此因）。
    @State private var path = NavigationPath()
    @State private var openedFollowHook = false
    /// 待上线预约点按提示 / 取消云端收藏确认（同一时间只弹一个）。
    @State private var notice: Notice?

    private struct Notice: Identifiable {
        let id = UUID()
        let title: String
        let message: String
        var confirmTitle: String?
        var onConfirm: (() -> Void)?
    }

    var body: some View {
        NavigationStack(path: $path) {
            content
                .navigationDestination(for: Drama.self) { drama in
                    DetailView(drama: drama)
                }
                .navigationDestination(for: ProducerRoute.self) { route in
                    ProducerView(drama: route.drama)
                }
                .navigationDestination(for: HongguoLoginRoute.self) { _ in
                    HongguoLoginView()
                }
        }
        .playbackLauncher(launcher)
        .alert(item: $notice) { notice in
            if let confirmTitle = notice.confirmTitle {
                Alert(
                    title: Text(notice.title),
                    message: Text(notice.message),
                    primaryButton: .destructive(Text(confirmTitle)) { notice.onConfirm?() },
                    secondaryButton: .cancel(Text("取消"))
                )
            } else {
                Alert(
                    title: Text(notice.title),
                    message: Text(notice.message),
                    dismissButton: .default(Text("知道了"))
                )
            }
        }
        .task {
            // 开发验证用：启动参数 -GUOAppOpenFollow N 直接打开「追剧与收藏」第 N 部的详情（只对这次启动有效）。
            if !openedFollowHook,
               let index = Int(UserDefaults.standard.string(forKey: "GUOAppOpenFollow") ?? ""),
               store.follows.indices.contains(index) {
                openedFollowHook = true
                path.append(store.follows[index].drama)
            }
        }
    }

    private var content: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 40) {
                accountRow
                continueWatching
                reservations
                followed
                if store.recentHistory.isEmpty && store.follows.isEmpty && sync.cloudFavorites.isEmpty {
                    TVStatusView(
                        icon: "heart.text.square",
                        title: "还没有追剧",
                        message: "在详情页按「追剧」，或看过的短剧，都会出现在这里",
                        expands: false
                    )
                    .frame(maxWidth: .infinity)
                    .padding(.horizontal, TVTheme.pageInset)
                }
            }
            .padding(.vertical, 40)
        }
    }

    // MARK: - 账号行

    @ViewBuilder
    private var accountRow: some View {
        HStack(alignment: .center, spacing: 24) {
            if sync.loggedIn {
                avatar
                VStack(alignment: .leading, spacing: 4) {
                    Text(sync.account.name.isEmpty ? "红果账号" : sync.account.name)
                        .font(.system(size: TVTheme.TextSize.body, weight: .semibold))
                        .foregroundColor(TVTheme.textPrimary)
                    Text(syncStatusText)
                        .font(.system(size: TVTheme.TextSize.caption2))
                        .foregroundColor(sync.lastError == nil ? TVTheme.textTertiary : TVTheme.accent)
                        .lineLimit(2)
                }
                Spacer()
                TVSecondaryButton(title: sync.loading ? "同步中…" : "刷新同步", icon: "arrow.clockwise") {
                    guard !sync.loading else { return }
                    sync.syncAll()
                }
                .opacity(sync.loading ? 0.5 : 1)
                TVSecondaryButton(title: "退出登录", icon: "person.crop.circle.badge.xmark") {
                    sync.logout()
                }
            } else {
                Image(systemName: "person.crop.circle")
                    .font(.system(size: 44))
                    .foregroundColor(TVTheme.textSecondary)
                VStack(alignment: .leading, spacing: 4) {
                    Text(sync.account.expired ? "红果登录已失效" : "未登录红果账号")
                        .font(.system(size: TVTheme.TextSize.body, weight: .semibold))
                        .foregroundColor(TVTheme.textPrimary)
                    Text("登录后观看历史、收藏与预约和红果 App 同步")
                        .font(.system(size: TVTheme.TextSize.caption2))
                        .foregroundColor(TVTheme.textTertiary)
                }
                Spacer()
                TVSecondaryLink(title: "登录红果", icon: "qrcode", value: HongguoLoginRoute())
            }
        }
        .padding(.horizontal, 80)
        .focusSection()
    }

    private var syncStatusText: String {
        if sync.loading { return "正在同步红果…" }
        if let error = sync.lastError { return error }
        if let note = sync.lastSyncNote { return note }
        return "已与红果同步"
    }

    @ViewBuilder
    private var avatar: some View {
        if let url = URL(string: sync.account.avatar), !sync.account.avatar.isEmpty {
            AsyncImage(url: url) { image in
                image.resizable().scaledToFill()
            } placeholder: {
                Image(systemName: "person.crop.circle.fill")
                    .font(.system(size: 44))
                    .foregroundColor(TVTheme.textSecondary)
            }
            .frame(width: 56, height: 56)
            .clipShape(Circle())
        } else {
            Image(systemName: "person.crop.circle.fill")
                .font(.system(size: 44))
                .foregroundColor(TVTheme.textSecondary)
        }
    }

    // MARK: - 继续观看

    @ViewBuilder
    private var continueWatching: some View {
        // 同一系列只留最新看的那一部（第二部看到一半就不再单独列第一部）。
        let history = SeriesGrouping.newestPartPerSeries(
            store.recentHistory, title: \.drama.title, source: \.drama.source
        )
        if !history.isEmpty {
            VStack(alignment: .leading, spacing: 8) {
                shelfHeader("继续观看", hint: "按播放键直接续播 · 长按可查看详情或移除")
                ScrollView(.horizontal, showsIndicators: false) {
                    LazyHStack(spacing: 40) {
                        ForEach(history, id: \.item.drama.id) { collapsed in
                            let entry = collapsed.item
                            Button {
                                launcher.play(entry.drama, store: store)
                            } label: {
                                ContinueWatchingCard(
                                    progress: entry,
                                    isLoading: launcher.loadingDramaID == entry.drama.id,
                                    seriesTitle: collapsed.seriesTitle,
                                    partLabel: collapsed.partLabel,
                                    updateBadge: store.updateBadge(for: entry.drama.id)
                                )
                            }
                            .buttonStyle(ContinueCardButtonStyle())
                            .onPlayPauseCommand { launcher.play(entry.drama, store: store) }
                            .contextMenu {
                                Button {
                                    path.append(entry.drama)
                                } label: {
                                    Label("查看详情", systemImage: "info.circle")
                                }
                                Button(role: .destructive) {
                                    store.deleteHistory(for: entry.drama)
                                } label: {
                                    Label("从观看记录中移除", systemImage: "trash")
                                }
                            }
                        }
                    }
                    // 给焦点放大与投影留出空间
                    .padding(.horizontal, 80)
                    .padding(.vertical, 30)
                }
            }
        }
    }

    // MARK: - 预约

    @ViewBuilder
    private var reservations: some View {
        VStack(alignment: .leading, spacing: 8) {
            shelfHeader("预约", hint: sync.loggedIn ? "红果 App 里预约的剧" : nil)
            if !sync.loggedIn {
                HStack(spacing: 20) {
                    Text("登录红果后，这里显示你在红果 App 里预约的剧")
                        .font(.system(size: TVTheme.TextSize.body))
                        .foregroundColor(TVTheme.textSecondary)
                    TVSecondaryLink(title: "登录红果", icon: "qrcode", value: HongguoLoginRoute())
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.horizontal, 80)
                .padding(.vertical, 12)
                .focusSection()
            } else if sync.cloudReservations.isEmpty {
                Text(sync.loading ? "正在同步红果预约…" : "还没有预约的剧，在红果 App 里预约后点「刷新同步」")
                    .font(.system(size: TVTheme.TextSize.body))
                    .foregroundColor(TVTheme.textSecondary)
                    .padding(.horizontal, 80)
                    .padding(.vertical, 12)
            } else {
                ScrollView(.horizontal, showsIndicators: false) {
                    LazyHStack(alignment: .top, spacing: 40) {
                        ForEach(sync.cloudReservations, id: \.seriesId) { item in
                            reservationCard(item)
                        }
                    }
                    .padding(.horizontal, 80)
                    .padding(.vertical, 30)
                }
            }
        }
    }

    @ViewBuilder
    private func reservationCard(_ item: HongguoCloudReservation) -> some View {
        let drama = Drama(cloudSeriesId: item.seriesId, title: item.title, cover: item.cover, episodes: item.episodes)
        if item.upcoming {
            // 待上线：点按给提示，不进详情（还没有分集可播）。
            TVPosterCard(
                drama: drama,
                subtitle: item.caption,
                badge: item.heat.isEmpty ? "待上线" : item.heat,
                onSelect: {
                    notice = Notice(
                        title: item.title,
                        message: "「\(item.title)」\(item.heat.isEmpty ? "待上线" : item.heat)，上线后可观看"
                    )
                }
            )
            .frame(width: 200)
        } else {
            TVPosterCard(
                drama: drama,
                subtitle: item.caption,
                isLoading: launcher.loadingDramaID == drama.id
            )
            .frame(width: 200)
            .onPlayPauseCommand { launcher.play(drama, store: store) }
        }
    }

    // MARK: - 追剧与收藏

    @ViewBuilder
    private var followed: some View {
        let cloudOnly = HongguoSyncLogic.cloudOnlyFavorites(
            cloud: sync.cloudFavorites,
            localDramaIDs: Set(store.follows.map(\.drama.id))
        )
        if !store.follows.isEmpty || !cloudOnly.isEmpty {
            VStack(alignment: .leading, spacing: 8) {
                shelfHeader("追剧与收藏", hint: "长按可取消追剧")
                ScrollView(.horizontal, showsIndicators: false) {
                    LazyHStack(alignment: .top, spacing: 40) {
                        // 本地追剧保持原顺序在前（取消走 toggleFollow，回调写回云端收藏）。
                        ForEach(store.follows, id: \.drama.id) { follow in
                            TVPosterCard(
                                drama: follow.drama,
                                subtitle: followCaption(follow.drama),
                                badge: store.updateBadge(for: follow.drama.id),
                                isLoading: launcher.loadingDramaID == follow.drama.id
                            )
                            .frame(width: 200)
                            .onPlayPauseCommand { launcher.play(follow.drama, store: store) }
                            .contextMenu {
                                Button(role: .destructive) {
                                    store.toggleFollow(follow.drama)
                                } label: {
                                    Label("取消追剧", systemImage: "bookmark.slash")
                                }
                            }
                        }
                        // 云端独有收藏并入后面，带「收藏」角标；取消只取消云端。
                        ForEach(cloudOnly, id: \.seriesId) { item in
                            let drama = Drama(
                                cloudSeriesId: item.seriesId, title: item.title,
                                cover: item.cover, episodes: item.episodes
                            )
                            TVPosterCard(
                                drama: drama,
                                subtitle: item.episodes > 0 ? "红果收藏 · 共 \(item.episodes) 集" : "红果收藏",
                                badge: "收藏",
                                isLoading: launcher.loadingDramaID == drama.id
                            )
                            .frame(width: 200)
                            .onPlayPauseCommand { launcher.play(drama, store: store) }
                            .contextMenu {
                                Button(role: .destructive) {
                                    notice = Notice(
                                        title: "取消收藏",
                                        message: "「\(item.title)」会从红果收藏里移除。",
                                        confirmTitle: "取消收藏",
                                        onConfirm: {
                                            Task {
                                                let confirmed = await sync.removeCloudFavorite(item)
                                                if !confirmed {
                                                    notice = Notice(
                                                        title: "取消收藏",
                                                        message: "取消收藏未能同步到红果，请刷新后重试"
                                                    )
                                                }
                                            }
                                        }
                                    )
                                } label: {
                                    Label("取消收藏", systemImage: "bookmark.slash")
                                }
                            }
                        }
                    }
                    .padding(.horizontal, 80)
                    .padding(.vertical, 30)
                }
            }
        }
    }

    private func followCaption(_ drama: Drama) -> String {
        let latest = store.latestProgress(for: drama.id)
        // 追剧里存的是目录版剧信息，观看记录里是详情版：哪边知道总集数就用哪边。
        let total = max(drama.episodes, latest?.drama.episodes ?? 0)
        return WatchStatus(
            latestEpisode: latest?.episode,
            position: latest?.position ?? 0,
            duration: latest?.duration ?? 0,
            totalEpisodes: total
        ).posterCaption
    }

    private func shelfHeader(_ title: String, hint: String?) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 16) {
            Text(title)
                .font(.system(size: TVTheme.TextSize.headline, weight: .bold))
                .foregroundColor(TVTheme.textPrimary)
            if let hint {
                Text(hint)
                    .font(.system(size: TVTheme.TextSize.caption))
                    .foregroundColor(TVTheme.textTertiary)
            }
        }
        .padding(.horizontal, 80)
    }
}
