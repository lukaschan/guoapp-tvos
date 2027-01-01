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

    // 手机号（默认 +86，记住上次所选国家/地区区号）
    @AppStorage("hongguoPhoneCountryCode") private var savedCountryCode = HongguoPhoneLogic.defaultCountryCode
    @State private var customArea = ""
    @State private var showCountryPicker = false
    @State private var phone = ""
    @State private var code = ""
    @State private var sent = false
    @State private var showAppCodeGuide = false
    @State private var captchaRequired = false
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
                .frame(maxWidth: .infinity, alignment: .leading)
                .focusSection()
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
        .sheet(isPresented: $showCountryPicker) {
            TVOptionSheet(
                title: "选择国家 / 地区",
                options: countryPickerOptions,
                selection: countryPickerSelection
            )
        }
        .onAppear {
            if HongguoPhoneLogic.country(forCode: savedCountryCode) == nil,
               savedCountryCode != HongguoPhoneLogic.customCountryOption {
                customArea = HongguoPhoneLogic.digitsOnly(savedCountryCode)
            }
        }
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

    private var isCustomCountry: Bool {
        savedCountryCode == HongguoPhoneLogic.customCountryOption
            || HongguoPhoneLogic.country(forCode: savedCountryCode) == nil
    }

    private var effectiveCountryCode: String {
        if let preset = HongguoPhoneLogic.country(forCode: savedCountryCode) {
            return preset.code
        }
        return HongguoPhoneLogic.normalizeCountryCode(customArea) ?? ""
    }

    private var countryButtonTitle: String {
        if let preset = HongguoPhoneLogic.country(forCode: savedCountryCode) {
            return "\(preset.name) \(preset.code)"
        }
        if let custom = HongguoPhoneLogic.normalizeCountryCode(customArea) {
            return "其他 \(custom)"
        }
        return "其他区号"
    }

    private var countryPickerOptions: [TVOption<String>] {
        HongguoPhoneCountry.presets.map { TVOption(value: $0.code, label: $0.optionLabel) }
            + [TVOption(value: HongguoPhoneLogic.customCountryOption, label: "其他国家 / 地区（手动输入区号）")]
    }

    private var countryPickerSelection: Binding<String> {
        Binding(
            get: {
                HongguoPhoneLogic.country(forCode: savedCountryCode)?.code ?? HongguoPhoneLogic.customCountryOption
            },
            set: { newValue in
                savedCountryCode = newValue
                if newValue != HongguoPhoneLogic.customCountryOption {
                    customArea = ""
                }
                sent = false
                error = nil
                captchaRequired = false
            }
        )
    }

    private var phoneBinding: Binding<String> {
        Binding(
            get: { phone },
            set: { newValue in
                if newValue != phone {
                    phone = newValue
                    sent = false
                }
            }
        )
    }

    private var customAreaBinding: Binding<String> {
        Binding(
            get: { customArea },
            set: { newValue in
                let filtered = String(HongguoPhoneLogic.digitsOnly(newValue).prefix(3))
                if filtered != customArea {
                    customArea = filtered
                    sent = false
                }
            }
        )
    }

    private var validatedPhone: Result<String, HongguoPhoneValidationError> {
        HongguoPhoneLogic.validate(countryCode: effectiveCountryCode, rawLocal: phone)
    }

    private var canSubmitLogin: Bool {
        if case .success = validatedPhone {
            return HongguoPhoneLogic.isValidCode(code)
        }
        return false
    }

    @ViewBuilder
    private var phonePane: some View {
        if let mfa {
            mfaPane(mfa)
        } else {
            let leftColumnWidth: CGFloat = isCustomCountry ? 860 : 800
            HStack(alignment: .top, spacing: 44) {
                VStack(alignment: .leading, spacing: 24) {
                    VStack(alignment: .leading, spacing: 10) {
                        Text("手机号")
                            .font(.system(size: TVTheme.TextSize.caption, weight: .semibold))
                            .foregroundColor(TVTheme.textSecondary)
                        HStack(spacing: 16) {
                            TVSecondaryButton(title: countryButtonTitle, icon: "globe") {
                                guard !busy else { return }
                                showCountryPicker = true
                            }
                            .lineLimit(1)
                            .fixedSize(horizontal: true, vertical: false)
                            .opacity(busy ? 0.5 : 1)
                            if isCustomCountry {
                                TextField("区号", text: customAreaBinding)
                                    .keyboardType(.numberPad)
                                    .font(.system(size: TVTheme.TextSize.body))
                                    .padding(.horizontal, 22)
                                    .padding(.vertical, 18)
                                    .background(RoundedRectangle(cornerRadius: 16, style: .continuous).fill(TVTheme.surface))
                                    .frame(width: 190)
                            }
                            TextField(HongguoPhoneLogic.placeholder(forCode: effectiveCountryCode), text: phoneBinding)
                                .keyboardType(.numberPad)
                                .font(.system(size: TVTheme.TextSize.body))
                                .padding(.horizontal, 28)
                                .padding(.vertical, 18)
                                .background(RoundedRectangle(cornerRadius: 16, style: .continuous).fill(TVTheme.surface))
                                .frame(width: isCustomCountry ? 380 : 460)
                        }
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .focusSection()
                    }
                    HStack(alignment: .bottom, spacing: 20) {
                        field(title: "验证码", text: $code, placeholder: "短信验证码", width: 420)
                        TVSecondaryButton(
                            title: cooldown > 0 ? "\(cooldown) 秒后重发" : (sent ? "重新发送" : "发送验证码"),
                            icon: "message"
                        ) {
                            Task { await sendCode() }
                        }
                        .lineLimit(1)
                        .fixedSize(horizontal: true, vertical: false)
                        .opacity(busy || cooldown > 0 ? 0.5 : 1)
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .focusSection()
                    // 不对登录按钮使用 .disabled(!canSubmitLogin)：tvOS 上动态由禁用切可用
                    // 会触发焦点系统缓存卡死；撑满左栏的 focusSection 确保从「验证码」或「发送验证码」下移均可直达。
                    HStack {
                        TVPrimaryButton(title: "登录", icon: "person.crop.circle", isLoading: busy) {
                            Task { await login() }
                        }
                        .lineLimit(1)
                        .fixedSize(horizontal: true, vertical: false)
                        .opacity(canSubmitLogin && !busy ? 1 : 0.6)
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .focusSection()
                }
                .frame(width: leftColumnWidth, alignment: .leading)
                if showAppCodeGuide || effectiveCountryCode != HongguoPhoneLogic.defaultCountryCode {
                    appCodeGuideCard
                }
            }
        }
    }

    private var appCodeGuideCard: some View {
        let displayCode = effectiveCountryCode.isEmpty ? "对应区号" : effectiveCountryCode
        let localDigits = HongguoPhoneLogic.digitsOnly(phone)
        let numberHint = localDigits.isEmpty ? "你的手机号" : localDigits
        return VStack(alignment: .leading, spacing: 14) {
            Text(captchaRequired ? "发码需要人机验证？用手机「红果短剧」App 获取验证码" : "用手机「红果短剧」App 获取验证码")
                .font(.system(size: TVTheme.TextSize.callout, weight: .bold))
                .foregroundColor(captchaRequired ? TVTheme.accent : TVTheme.textPrimary)
            Text("1. 打开手机上的「红果短剧」App 进入登录页，区号选 \(displayCode)，输入手机号 \(numberHint)，点「获取验证码」（有滑块验证就在 App 里完成）。")
                .font(.system(size: TVTheme.TextSize.caption))
                .foregroundColor(TVTheme.textSecondary)
            Text("2. 收到短信后不要在手机 App 里填写，把验证码填到左侧「验证码」框，直接点「登录」。")
                .font(.system(size: TVTheme.TextSize.caption))
                .foregroundColor(TVTheme.textSecondary)
            Text("3. 验证码几分钟内有效，过期了在手机 App 里重新获取即可。")
                .font(.system(size: TVTheme.TextSize.caption))
                .foregroundColor(TVTheme.textTertiary)
        }
        .padding(.horizontal, 28)
        .padding(.vertical, 24)
        .frame(maxWidth: 720, alignment: .leading)
        .background(
            RoundedRectangle(cornerRadius: 18, style: .continuous)
                .fill(TVTheme.surfaceDim)
                .overlay(
                    RoundedRectangle(cornerRadius: 18, style: .continuous)
                        .strokeBorder(captchaRequired ? TVTheme.accent.opacity(0.6) : TVTheme.surface, lineWidth: 2)
                )
        )
    }

    private func field(title: String, text: Binding<String>, placeholder: String, width: CGFloat = 560) -> some View {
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
                .frame(width: width)
        }
    }

    private func mfaPane(_ step: HongguoLoginStep) -> some View {
        let displayPhone = HongguoPhoneLogic.displayNumber(countryCode: effectiveCountryCode, rawLocal: phone)
        return VStack(alignment: .leading, spacing: 24) {
            Text("红果要求短信验证")
                .font(.system(size: TVTheme.TextSize.headline, weight: .bold))
                .foregroundColor(TVTheme.textPrimary)
            Text("用刚才填的手机号（\(displayPhone)），向 \(step.mfaNumber) 发送下面这条短信。发出后这里会自动登录。")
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
            .opacity(busy ? 0.6 : 1)
        }
    }

    private func sendCode() async {
        guard !busy, cooldown == 0 else { return }
        let canonical: String
        switch validatedPhone {
        case .success(let value):
            canonical = value
        case .failure(let validationError):
            error = validationError.localizedDescription
            return
        }
        if isCustomCountry, !effectiveCountryCode.isEmpty {
            savedCountryCode = effectiveCountryCode
        }
        busy = true
        error = nil
        captchaRequired = false
        do {
            try await CoreClient.shared.hongguoPhoneSend(phone: canonical)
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
            let message = error.localizedDescription
            self.error = message
            showAppCodeGuide = true
            captchaRequired = HongguoPhoneLogic.isCaptchaError(message)
        }
    }

    private func login() async {
        guard !busy else { return }
        let canonical: String
        switch validatedPhone {
        case .success(let value):
            canonical = value
        case .failure(let validationError):
            error = validationError.localizedDescription
            return
        }
        let trimmedCode = code.trimmingCharacters(in: .whitespacesAndNewlines)
        guard HongguoPhoneLogic.isValidCode(trimmedCode) else {
            error = "请输入短信里的验证码"
            return
        }
        if isCustomCountry, !effectiveCountryCode.isEmpty {
            savedCountryCode = effectiveCountryCode
        }
        busy = true
        error = nil
        do {
            let step = try await CoreClient.shared.hongguoPhoneLogin(phone: canonical, code: trimmedCode)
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
        if manual {
            guard !busy else { return }
            busy = true
        }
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
