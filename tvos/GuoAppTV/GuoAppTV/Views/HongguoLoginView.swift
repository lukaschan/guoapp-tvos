import SwiftUI

/// 红果登录页的导航路由值：与 Drama 一样走值链接 + navigationDestination 注册，
/// 不用闭包目标链接（tvOS 16 上会被父视图重绘重复触发）。
struct HongguoLoginRoute: Hashable {}

/// 红果登录：二维码与手机号两种方式，遥控器焦点可达。
/// 语义照 guoapp2 lib/hongguo_login_view.dart：二维码 2 秒轮询、过期刷新；
/// 手机号 60 秒重发倒计时，上行短信二次验证时显示号码与内容并 4 秒轮询。
/// 登录成功自动同步并返回追剧页；离开页面取消进行中的登录流程。
struct HongguoLoginView: View {
    @EnvironmentObject private var sync: HongguoSync
    @Environment(\.dismiss) private var dismiss

    private enum Mode { case qr, phone }
    @State private var mode: Mode = .qr
    @State private var busy = false
    @State private var error: String?

    // 二维码
    @State private var qr: HongguoQrLogin?
    @State private var qrTask: Task<Void, Never>?

    // 手机号
    @State private var phone = ""
    @State private var code = ""
    @State private var sent = false
    @State private var cooldown = 0
    @State private var mfa: HongguoLoginStep?
    @State private var mfaTask: Task<Void, Never>?
    @State private var cooldownTask: Task<Void, Never>?

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 36) {
                VStack(alignment: .leading, spacing: 10) {
                    Text("登录红果账号")
                        .font(.system(size: TVTheme.TextSize.title2, weight: .bold))
                        .foregroundColor(TVTheme.textPrimary)
                    Text("登录后观看历史、收藏与预约会和红果 App 同步，追剧与播放进度也会写回红果。")
                        .font(.system(size: TVTheme.TextSize.body))
                        .foregroundColor(TVTheme.textSecondary)
                }
                HStack(spacing: 20) {
                    TVChip(title: "扫码登录", isSelected: mode == .qr) { switchMode(.qr) }
                    TVChip(title: "手机号登录", isSelected: mode == .phone) { switchMode(.phone) }
                }
                if let error {
                    Text(error)
                        .font(.system(size: TVTheme.TextSize.body))
                        .foregroundColor(TVTheme.accent)
                }
                switch mode {
                case .qr: qrPane
                case .phone: phonePane
                }
            }
            .padding(.horizontal, 80)
            .padding(.vertical, 48)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        .background(TVTheme.background)
        .task { await startQr() }
        .onDisappear { cancelFlows() }
    }

    // MARK: - 二维码

    @ViewBuilder
    private var qrPane: some View {
        HStack(alignment: .top, spacing: 48) {
            ZStack {
                RoundedRectangle(cornerRadius: 20, style: .continuous)
                    .fill(Color.white)
                if let qr, let image = UIImage(data: qr.imageData) {
                    Image(uiImage: image)
                        .resizable()
                        .interpolation(.none)
                        .scaledToFit()
                        .padding(24)
                } else {
                    ProgressView()
                }
            }
            .frame(width: 420, height: 420)
            VStack(alignment: .leading, spacing: 24) {
                Text("用手机上的红果 App 扫码登录")
                    .font(.system(size: TVTheme.TextSize.headline, weight: .bold))
                    .foregroundColor(TVTheme.textPrimary)
                Text("打开红果 App 的扫一扫，对准左边二维码。\n注意：要用另一台手机扫，截图或相册里的二维码红果不认。")
                    .font(.system(size: TVTheme.TextSize.body))
                    .foregroundColor(TVTheme.textSecondary)
                TVSecondaryButton(title: qr == nil ? "获取二维码" : "刷新二维码", icon: "arrow.clockwise") {
                    Task { await startQr() }
                }
            }
        }
    }

    private func startQr() async {
        guard mode == .qr, !busy else { return }
        busy = true
        error = nil
        qrTask?.cancel()
        if let old = qr {
            await CoreClient.shared.hongguoQrCancel(loginId: old.loginId)
            qr = nil
        }
        do {
            let started = try await CoreClient.shared.hongguoQrStart()
            qr = started
            busy = false
            qrTask = Task { await pollQr(loginId: started.loginId) }
        } catch {
            busy = false
            self.error = error.localizedDescription
        }
    }

    private func pollQr(loginId: String) async {
        while !Task.isCancelled {
            try? await Task.sleep(nanoseconds: 2_000_000_000)
            guard !Task.isCancelled else { return }
            do {
                let step = try await CoreClient.shared.hongguoQrPoll(loginId: loginId)
                if step.signedIn {
                    finish(step.account)
                    return
                }
                if step.status == "expired" {
                    qr = nil
                    error = "二维码已过期，点「刷新二维码」重新获取"
                    return
                }
            } catch {
                if !Task.isCancelled { self.error = error.localizedDescription }
                return
            }
        }
    }

    // MARK: - 手机号

    @ViewBuilder
    private var phonePane: some View {
        if let mfa {
            mfaPane(mfa)
        } else {
            VStack(alignment: .leading, spacing: 24) {
                field(title: "手机号", text: $phone, placeholder: "11 位手机号")
                HStack(spacing: 20) {
                    field(title: "验证码", text: $code, placeholder: "短信验证码")
                        .frame(width: 420)
                    TVSecondaryButton(
                        title: cooldown > 0 ? "\(cooldown) 秒后重发" : (sent ? "重新发送" : "发送验证码"),
                        icon: "message"
                    ) {
                        Task { await sendCode() }
                    }
                    .disabled(busy || cooldown > 0)
                    .opacity(cooldown > 0 ? 0.5 : 1)
                }
                TVPrimaryButton(title: "登录", icon: "person.crop.circle", isLoading: busy) {
                    Task { await login() }
                }
                .disabled(busy || !sent)
                .opacity(sent ? 1 : 0.5)
            }
        }
    }

    private func field(title: String, text: Binding<String>, placeholder: String) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            Text(title)
                .font(.system(size: TVTheme.TextSize.caption, weight: .semibold))
                .foregroundColor(TVTheme.textSecondary)
            TextField(placeholder, text: text)
                .keyboardType(.numberPad)
                .font(.system(size: TVTheme.TextSize.body))
                .padding(.horizontal, 28)
                .padding(.vertical, 18)
                .background(RoundedRectangle(cornerRadius: 16, style: .continuous).fill(TVTheme.surface))
                .frame(width: 560)
        }
    }

    private func mfaPane(_ step: HongguoLoginStep) -> some View {
        VStack(alignment: .leading, spacing: 24) {
            Text("红果要求短信验证")
                .font(.system(size: TVTheme.TextSize.headline, weight: .bold))
                .foregroundColor(TVTheme.textPrimary)
            Text("用刚才填的手机号，向 \(step.mfaNumber) 发送下面这条短信。发出后这里会自动登录。")
                .font(.system(size: TVTheme.TextSize.body))
                .foregroundColor(TVTheme.textSecondary)
            Text(step.mfaContent)
                .font(.system(size: TVTheme.TextSize.title2, weight: .bold))
                .foregroundColor(TVTheme.textPrimary)
                .padding(.horizontal, 36)
                .padding(.vertical, 24)
                .background(RoundedRectangle(cornerRadius: 16, style: .continuous).fill(TVTheme.surface))
            TVPrimaryButton(title: "立即验证", icon: "checkmark.circle", isLoading: busy) {
                Task { await verify(manual: true) }
            }
            .disabled(busy)
        }
    }

    private func sendCode() async {
        let digits = phone.filter(\.isNumber)
        guard digits.count == 11 else {
            error = "请输入正确的 11 位手机号"
            return
        }
        busy = true
        error = nil
        do {
            try await CoreClient.shared.hongguoPhoneSend(phone: digits)
            sent = true
            busy = false
            cooldown = 60
            cooldownTask?.cancel()
            cooldownTask = Task {
                while cooldown > 0, !Task.isCancelled {
                    try? await Task.sleep(nanoseconds: 1_000_000_000)
                    if cooldown > 0 { cooldown -= 1 }
                }
            }
        } catch {
            busy = false
            self.error = error.localizedDescription
        }
    }

    private func login() async {
        busy = true
        error = nil
        do {
            let step = try await CoreClient.shared.hongguoPhoneLogin(code: code.trimmingCharacters(in: .whitespaces))
            busy = false
            if step.signedIn {
                finish(step.account)
            } else if step.status == "mfa" {
                mfa = step
                startMfaPolling()
            } else {
                error = "登录未完成，请重试"
            }
        } catch {
            busy = false
            self.error = error.localizedDescription
        }
    }

    private func startMfaPolling() {
        mfaTask?.cancel()
        mfaTask = Task {
            // 4 秒一轮，最多约 3 分钟（与 guoapp2 一致）。
            for _ in 0..<45 {
                try? await Task.sleep(nanoseconds: 4_000_000_000)
                guard !Task.isCancelled, mfa != nil else { return }
                await verify(manual: false)
                if mfa == nil { return }
            }
            if mfa != nil {
                error = "还没收到验证短信，发出后点「立即验证」"
            }
        }
    }

    private func verify(manual: Bool) async {
        if manual { busy = true }
        do {
            let step = try await CoreClient.shared.hongguoPhoneVerify()
            if step.signedIn {
                mfaTask?.cancel()
                finish(step.account)
            } else if manual {
                busy = false
                error = "还没收到你发的短信，发出后稍等几秒"
            }
        } catch {
            mfaTask?.cancel()
            busy = false
            mfa = nil
            sent = false
            self.error = error.localizedDescription
        }
    }

    // MARK: - 共用

    private func switchMode(_ newMode: Mode) {
        guard mode != newMode else { return }
        mode = newMode
        error = nil
        if newMode == .qr {
            mfaTask?.cancel()
            if qr == nil { Task { await startQr() } }
        } else {
            qrTask?.cancel()
            if let qr {
                Task { await CoreClient.shared.hongguoQrCancel(loginId: qr.loginId) }
                self.qr = nil
            }
        }
    }

    private func finish(_ account: HongguoAccount) {
        qrTask?.cancel()
        mfaTask?.cancel()
        sync.onSignedIn(account)
        dismiss()
    }

    private func cancelFlows() {
        qrTask?.cancel()
        mfaTask?.cancel()
        cooldownTask?.cancel()
        if let qr {
            Task { await CoreClient.shared.hongguoQrCancel(loginId: qr.loginId) }
        }
        Task { await CoreClient.shared.hongguoPhoneCancel() }
    }
}
