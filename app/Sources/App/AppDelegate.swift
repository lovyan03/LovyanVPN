import AppKit
import Combine
import SwiftUI

final class AppDelegate: NSObject, NSApplicationDelegate, NSWindowDelegate {
    private let model: AppModel
    private let panel = PanelState()
    private var item: NSStatusItem!
    /// パネルのウィンドウ。最初に開くときに作り、閉じても捨てない (位置・大きさ・選んでいたタブを、次に開くまで持つ)。
    private var window: NSWindow?
    private var watch: AnyCancellable?
    private var micWatch: AnyCancellable?
    private var micStandbyWatch: AnyCancellable?
    private var micDemandWatch: AnyCancellable?
    private var micMuteWatch: AnyCancellable?
    private var micPeerStandbyWatch: AnyCancellable?
    private var hotKeyWatch: AnyCancellable?
    private var tabWatch: AnyCancellable?
    private let hotKeyManager = GlobalHotKeyManager()

    init(options: Options) {
        model = AppModel(options: options)
    }

    func applicationDidFinishLaunching(_ note: Notification) {
        item = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
        item.button?.target = self
        item.button?.action = #selector(openPanel(_:))
        item.button?.sendAction(on: [.leftMouseUp, .rightMouseUp])
        NSApp.mainMenu = Self.mainMenu()

        hotKeyManager.onToggleSend = { [weak self] in
            guard let self, self.model.remoteMicHotKeyEnabled, self.model.evaluation.status?.role == "initiator" else { return }
            self.model.toggleRemoteMicQuick()
        }
        hotKeyManager.onToggleMute = { [weak self] in
            guard let self, self.model.remoteMicHotKeyEnabled, self.model.evaluation.status?.role == "initiator", self.model.remoteMicActive else { return }
            self.model.toggleRemoteMicMute()
        }

        // @Published の sink は willSet で発火するため、モデルを再読せず引数で渡された新しい値を必ず使う
        watch = model.$evaluation.sink { [weak self] ev in
            self?.refreshStatusItem(evaluation: ev)
            self?.syncHotKeys(role: ev.status?.role)
        }
        micWatch = model.$remoteMicActive.sink { [weak self] active in
            self?.refreshStatusItem(active: active)
        }
        micStandbyWatch = model.$remoteMicStandby.sink { [weak self] standby in
            self?.refreshStatusItem(standby: standby)
        }
        micDemandWatch = model.$remoteMicExternalDemand.sink { [weak self] demand in
            self?.refreshStatusItem(demand: demand)
        }
        micMuteWatch = model.$remoteMicMuted.sink { [weak self] muted in
            self?.refreshStatusItem(muted: muted)
        }
        micPeerStandbyWatch = model.$remoteMicPeerStandby.sink { [weak self] peerStandby in
            self?.refreshStatusItem(peerStandby: peerStandby)
        }
        hotKeyWatch = model.$remoteMicHotKeyEnabled.sink { [weak self] enabled in
            self?.syncHotKeys(hotKeyEnabled: enabled)
        }
        // 利用者が見ているタブを、画面の状態へ伝える (見ていない失敗の印を、そのタブを開いたときに消すため)。
        // 見ているのは、ウィンドウが表示されていて、最小化されていない間の、選んでいるタブ (Core の panelViewing)。
        // 伝えるのは、タブの切り替え (ここ) と、ウィンドウを開いたとき (openPanel)・閉じたとき (windowWillClose)・
        // 最小化したとき・戻したとき・アプリを隠したとき・戻したとき (syncViewing)。
        tabWatch = panel.$tab.sink { [weak self] tab in
            guard let self = self, let window = self.window else { return }
            self.model.setViewing(panelViewing(shown: window.isVisible, miniaturized: window.isMiniaturized, tab: tab))
        }
        model.start()
        syncHotKeys()
    }

    private func syncHotKeys(hotKeyEnabled: Bool? = nil, role: String?? = nil) {
        let enabled = hotKeyEnabled ?? model.remoteMicHotKeyEnabled
        let resolvedRole = role ?? model.evaluation.status?.role
        let shouldEnable = model.isRemoteMicAdminMode
            && enabled
            && resolvedRole == "initiator"
        if shouldEnable {
            hotKeyManager.register()
        } else {
            hotKeyManager.unregister()
        }
    }

    private func refreshStatusItem(
        evaluation: Evaluation? = nil,
        active: Bool? = nil,
        standby: Bool? = nil,
        demand: Bool? = nil,
        muted: Bool? = nil,
        peerStandby: Bool? = nil
    ) {
        let ev = evaluation ?? model.evaluation
        show(
            ev.health,
            tip: ev.headline,
            isResponder: ev.status?.role == "responder",
            micActive: active ?? model.remoteMicActive,
            micStandby: standby ?? model.remoteMicStandby,
            externalDemand: demand ?? model.remoteMicExternalDemand,
            micMuted: muted ?? model.remoteMicMuted,
            peerStandby: peerStandby ?? model.remoteMicPeerStandby
        )
    }

    private func showQuickMenu() {
        let menu = NSMenu()
        let openItem = NSMenuItem(title: "LovyanVPN パネルを開く", action: #selector(openPanel(_:)), keyEquivalent: "")
        openItem.target = self
        menu.addItem(openItem)

        let canOperate = model.isRemoteMicAdminMode && remoteMicAllowedByVPN(model.evaluation) && model.isRemoteMicKeySet
        let role = model.evaluation.status?.role
        if role == "initiator" || role == "responder" {
            menu.addItem(.separator())
            if role == "initiator" {
                let sendTitle = model.remoteMicActive ? "リモートマイク送信を停止 (⌃⌥M)" : "リモートマイク送信を開始 (⌃⌥M)"
                let sendItem = NSMenuItem(title: sendTitle, action: #selector(quickToggleMic(_:)), keyEquivalent: "")
                sendItem.target = self
                sendItem.isEnabled = canOperate || model.remoteMicActive
                menu.addItem(sendItem)

                if model.remoteMicActive {
                    let muteTitle = model.remoteMicMuted ? "ミュート解除 (⌃⌥⇧M)" : "ミュート (⌃⌥⇧M)"
                    let muteItem = NSMenuItem(title: muteTitle, action: #selector(quickToggleMute(_:)), keyEquivalent: "")
                    muteItem.target = self
                    menu.addItem(muteItem)
                }

                let standbyTitle = model.remoteMicStandby ? "自動連動待機をオフ" : "自動連動待機をオン"
                let standbyItem = NSMenuItem(title: standbyTitle, action: #selector(quickToggleStandby(_:)), keyEquivalent: "")
                standbyItem.target = self
                standbyItem.isEnabled = canOperate || model.remoteMicStandby
                menu.addItem(standbyItem)
            } else {
                let rxTitle = model.isRemoteMicRunning ? "リモートマイク受信待機を停止" : "リモートマイク受信待機を開始"
                let rxItem = NSMenuItem(title: rxTitle, action: #selector(quickToggleMic(_:)), keyEquivalent: "")
                rxItem.target = self
                rxItem.isEnabled = canOperate || model.isRemoteMicRunning
                menu.addItem(rxItem)
            }
        }
        item.menu = menu
        item.button?.performClick(nil)
        item.menu = nil
    }

    @objc private func quickToggleMic(_ sender: Any?) {
        model.toggleRemoteMicQuick()
    }

    @objc private func quickToggleMute(_ sender: Any?) {
        model.toggleRemoteMicMute()
    }

    @objc private func quickToggleStandby(_ sender: Any?) {
        model.toggleRemoteMicStandbyQuick()
    }

    /// ウィンドウを閉じても、アプリは終わらない (メニューバーに残り、項目を押せば、また開く)。
    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { false }

    /// アプリが前面に戻ったとき (システム設定でログイン項目を許可・無効にして戻ってきた場合など)。
    func applicationDidBecomeActive(_ note: Notification) {
        model.refreshLogin()
    }

    // ------------------------------------------------------------ パネルのウィンドウ

    /// メニューバーの項目を押した: 右クリック時はクイックメニュー、左クリック時はウィンドウを開く。既に開いていれば前面に出し、最小化していれば戻す。
    @objc private func openPanel(_ sender: Any?) {
        if !(sender is NSMenuItem), let ev = NSApp.currentEvent, ev.type == .rightMouseUp || ev.modifierFlags.contains(.control) {
            showQuickMenu(); return
        }
        model.refresh(); model.refreshLogin()
        let window = self.window ?? makeWindow()
        self.window = window
        if !window.isVisible && !window.isMiniaturized && !NSApp.isHidden {
            panel.tab = panelTabOnOpen(current: panel.tab, editingSettings: model.draftKind != nil)
        }
        NSApp.activate(ignoringOtherApps: true)
        if window.isMiniaturized { window.deminiaturize(sender) }
        window.makeKeyAndOrderFront(sender)
        syncViewing()
    }

    private func makeWindow() -> NSWindow {
        let style: NSWindow.StyleMask = [.titled, .closable, .miniaturizable, .resizable]
        // 既定の高さ。画面の使える領域に収まらないときは、収まる高さいっぱいまで
        let available = NSScreen.main.map { Double(NSWindow.contentRect(forFrameRect: $0.visibleFrame, styleMask: style).height) }
        let size = NSSize(width: panelWidth, height: panelDefaultContentHeight(available: available))
        let w = NSWindow(contentRect: NSRect(origin: .zero, size: size), styleMask: style, backing: .buffered, defer: false)
        w.title = "LovyanVPN"
        w.isReleasedWhenClosed = false
        w.delegate = self
        let host = NSHostingView(rootView: PanelView(model: model, state: panel))
        host.sizingOptions = [] // ウィンドウの大きさは、ここで決める (中身の大きさに合わせて、ウィンドウを伸び縮みさせない)
        w.contentView = host
        w.setContentSize(size)
        w.contentMinSize = NSSize(width: panelWidth, height: min(panelMinHeight, Double(size.height)))
        w.center()
        return w
    }

    /// 利用者が見ているタブを、ウィンドウの今の状態から決めて、画面の状態へ伝える。
    private func syncViewing() {
        guard let window = window else { return }
        model.setViewing(panelViewing(shown: window.isVisible, miniaturized: window.isMiniaturized, tab: panel.tab))
    }

    /// ウィンドウを閉じる (この時点では、まだ表示されているので、状態を読まずに「見ていない」と伝える)。
    /// 閉じている間に届いた失敗は「見ていない」と数える。
    func windowWillClose(_ notification: Notification) {
        model.setViewing(nil)
    }

    func windowDidMiniaturize(_ notification: Notification) { syncViewing() }
    func windowDidDeminiaturize(_ notification: Notification) { syncViewing() }
    func applicationDidHide(_ notification: Notification) { syncViewing() }
    func applicationDidUnhide(_ notification: Notification) { syncViewing() }

    /// メニューバーには出ない (Dock に出ないアプリ) が、キーの操作を受けるためのメニュー。
    /// 入力の欄での取り消し・切り取り・コピー・貼り付け・全選択と、ウィンドウを閉じる (⌘W)・最小化 (⌘M)。
    /// アプリの終了 (⌘Q) は入れない (常駐を、キーの打ち間違いで終わらせない。終了は「設定」のタブのボタン)。
    private static func mainMenu() -> NSMenu {
        func submenu(_ title: String, _ items: [(String, Selector, String, NSEvent.ModifierFlags)]) -> NSMenuItem {
            let menu = NSMenu(title: title)
            for (name, action, key, flags) in items {
                menu.addItem(withTitle: name, action: action, keyEquivalent: key).keyEquivalentModifierMask = flags
            }
            let item = NSMenuItem(title: title, action: nil, keyEquivalent: "")
            item.submenu = menu
            return item
        }
        let main = NSMenu()
        main.addItem(submenu("LovyanVPN", [])) // 先頭は、アプリのメニューとして扱われる (中身は無い)
        main.addItem(submenu("編集", [
            ("取り消す", Selector(("undo:")), "z", .command),
            ("やり直す", Selector(("redo:")), "z", [.command, .shift]),
            ("切り取り", #selector(NSText.cut(_:)), "x", .command),
            ("コピー", #selector(NSText.copy(_:)), "c", .command),
            ("貼り付け", #selector(NSText.paste(_:)), "v", .command),
            ("すべてを選択", #selector(NSText.selectAll(_:)), "a", .command),
        ]))
        main.addItem(submenu("ウィンドウ", [
            ("閉じる", #selector(NSWindow.performClose(_:)), "w", .command),
            ("しまう", #selector(NSWindow.performMiniaturize(_:)), "m", .command),
        ]))
        return main
    }

    func applicationWillTerminate(_ notification: Notification) {
        hotKeyManager.unregister()
        model.stopRemoteMic(reason: .userStop)
    }

    /// メニューバーの表示。色が見分けにくくても分かるよう、区分ごとに記号の形も変える。
    private func show(
        _ health: Health,
        tip: String,
        isResponder: Bool,
        micActive: Bool,
        micStandby: Bool,
        externalDemand: Bool,
        micMuted: Bool,
        peerStandby: Bool
    ) {
        guard let button = item.button else { return }
        let (symbol, color, fallback) = Self.look(health)
        let micSuffix: String
        let tipExtra: String
        if micActive {
            micSuffix = micMuted ? " MUTE" : " MIC"
            tipExtra = micMuted ? " (リモートマイク: ミュート中)" : " (リモートマイク稼働中)"
        } else if isResponder && externalDemand && !peerStandby {
            micSuffix = " MIC?"
            tipExtra = " (仮想マイク要求中・送信側が自動待機オフ)"
        } else if !isResponder && micStandby {
            micSuffix = " MIC…"
            tipExtra = " (リモートマイク: 自動連動待機中)"
        } else {
            micSuffix = ""
            tipExtra = ""
        }
        button.toolTip = "LovyanVPN: \(tip)\(tipExtra)"
        if var image = NSImage(systemSymbolName: symbol, accessibilityDescription: tip) {
            if let color = color, let tinted = image.withSymbolConfiguration(.init(paletteColors: [color])) {
                image = tinted
                image.isTemplate = false
            } else {
                image.isTemplate = true // メニューバーの色 (明暗) に合わせる
            }
            button.image = image
            button.title = micSuffix
        } else {
            button.image = nil
            button.title = "\(fallback)\(micSuffix)"
        }
    }

    static func look(_ health: Health) -> (symbol: String, color: NSColor?, fallback: String) {
        switch health {
        case .connected: return ("checkmark.shield.fill", .systemGreen, "VPN ✓")
        case .noLink: return ("exclamationmark.shield.fill", .systemOrange, "VPN !")
        case .stopped: return ("shield.slash", nil, "VPN ■")
        case .unknown: return ("questionmark.circle", nil, "VPN ?")
        }
    }
}
