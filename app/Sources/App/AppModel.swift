import AppKit
import Combine
import ServiceManagement

/// 編集中の接続先 1 件 (画面の行。並べ替えても欄の対応が崩れないよう、行ごとに識別子を持つ)。
struct DraftRow: Identifiable, Equatable {
    let id = UUID()
    var host = ""
    var port = ""

    init() {}
    init(_ row: EndpointRow) {
        host = row.host
        port = row.port
    }
}

/// 画面が見る状態。読み取り (2 秒ごと) と、利用者がボタンで起こす操作を受け持つ。
/// 開始・停止・再起動を起こすのは perform だけで、perform を呼ぶのはパネルのボタンだけ
/// (状態の読み取りの結果から、操作を自動で起こす経路は作らない)。
final class AppModel: ObservableObject {
    @Published private(set) var evaluation: Evaluation
    @Published private(set) var busy: String?          // 実行中の操作の名前 (無ければ nil)
    @Published private(set) var message = ""           // 最後の操作の結果
    @Published private(set) var messageIsError = false
    /// 最後の操作 (実行中のものを含む) があるタブ。結果 (message) は、このタブにだけ出す (画面の PanelView.swift の OperationNote)。
    @Published private(set) var messageTab = PanelTab.status
    /// まだ見ていない失敗の結果 (Core の Layout.swift)。結果が届いたときに、そのタブを開いていなければ、見出しに印を出す。
    @Published private(set) var unseen = UnseenFailures()
    /// 利用者が見ているタブ (パネルのウィンドウを閉じている・最小化している間は nil。Core の panelViewing)。
    /// AppDelegate が、ウィンドウの開閉・最小化とタブの切り替えのたびに setViewing で入れる。
    private(set) var viewing: PanelTab?
    /// 最後に読めた記録の末尾と、読んだ時刻 (まだ読んでいなければ nil)。「ログ」のタブに出す。読み取りに失敗しても、前の内容は残す。
    @Published private(set) var logText: String?
    @Published private(set) var logReadAt: Date?
    @Published private(set) var loginState = LoginItemState.unknown   // ログイン項目の、最後に取り直した状態
    @Published private(set) var loginNote = ""
    // 設定の編集 (編集中でなければ draftKind は nil)。編集中の内容は、定期の読み取りでは書き換えない
    @Published private(set) var draftKind: SettingsKind?
    @Published var draftRows: [DraftRow] = []          // 接続先 (initiator)
    @Published var draftPort = ""                      // 待ち受けのポート (responder)
    @Published private(set) var draftErrors: [String] = []   // アプリ側の検査で弾いた理由
    @Published private(set) var draftBasis = DraftBasis.published   // 編集の初期値を、何から作ったか
    /// 編集の対象のプロファイル (編集を始めた時点で、公開用の状態に出ていた名前。項目が無ければ nil)。
    /// 適用は root 側の「今の有効なプロファイル」を書き換えるので、適用するときに、今の名前と同じであることを確かめる。
    private(set) var draftProfile: String?
    /// 適用が成功して、まだ反映を確認できていない値 (保存済みの値)。公開値 (evaluation) とは別に持つ (Core の Pending.swift)。
    @Published private(set) var pending = PendingSettings()
    // MTU の編集 (initiator 専用。接続先編集とは独立して編集・反映待ち管理する)
    @Published private(set) var editingMTU = false
    @Published var draftMTU = ""
    @Published private(set) var draftMTUErrors: [String] = []
    private(set) var draftMTUProfile: String?
    @Published private(set) var pendingMTU = PendingSettings()
    // プロファイル (Core の Profiles.swift)
    /// このアプリからの切り替えが成功して、まだ反映を確認できていない切り替え先。
    @Published private(set) var pendingSwitch = PendingSwitch()
    @Published private(set) var profileEdit: ProfileEdit?   // 追加・名前の変更の入力中 (無ければ nil)
    @Published var profileNameDraft = ""                    // 追加する名前・新しい名前
    @Published private(set) var profileJSON: String?        // 追加する内容 (貼り付けたもの。事前共有鍵を含むので、画面には出さない)
    @Published private(set) var profileErrors: [String] = []
    // AirPlay 連動 (Core の AirPlay.swift)。既定オフ (利用者がオンにしたときだけ開始・停止に連動する)
    static let airPlayLinkKey = "airPlayLinkEnabled"
    @Published private(set) var airPlaySetting: AirPlaySetting
    @Published var airPlayLinkEnabled: Bool {
        didSet { defaults?.set(airPlayLinkEnabled, forKey: Self.airPlayLinkKey) }
    }

    // リモートマイク連携 (Core の RemoteMic.swift / RemoteMicEngine.swift)。既定オフ。
    static let remoteMicTargetIPKey = "remoteMicTargetIP"
    static let remoteMicSampleRateKey = "remoteMicSampleRate"
    static let remoteMicVoiceProcKey = "remoteMicVoiceProcessing"
    static let remoteMicDeviceUIDKey = "remoteMicDeviceUID"
    static let remoteMicAutoReceiveKey = "remoteMicAutoReceive"
    static let remoteMicAutoStopKey = "remoteMicAutoStop"
    static let remoteMicHotKeyEnabledKey = "remoteMicHotKeyEnabled"
    @Published private(set) var remoteMicState: RemoteMicRuntimeState = .idle
    @Published private(set) var remoteMicActive: Bool = false
    @Published private(set) var remoteMicStandby: Bool = false
    @Published private(set) var remoteMicExternalDemand: Bool = false
    @Published private(set) var remoteMicPeerStandby: Bool = false
    @Published private(set) var remoteMicLevel: Float = 0.0
    @Published private(set) var remoteMicMuted: Bool = false
    @Published private(set) var remoteMicDetail: String = ""
    @Published private(set) var remoteMicKeyFingerprint: String? = nil
    @Published private(set) var remoteMicDevices: [AudioOutputDeviceInfo] = []
    @Published var remoteMicTargetIP: String {
        didSet { defaults?.set(remoteMicTargetIP, forKey: Self.remoteMicTargetIPKey) }
    }
    @Published var remoteMicSampleRate: UInt32 {
        didSet { defaults?.set(Int(remoteMicSampleRate), forKey: Self.remoteMicSampleRateKey) }
    }
    @Published var remoteMicVoiceProcessing: Bool {
        didSet { defaults?.set(remoteMicVoiceProcessing, forKey: Self.remoteMicVoiceProcKey) }
    }
    @Published var remoteMicDeviceUID: String {
        didSet { defaults?.set(remoteMicDeviceUID, forKey: Self.remoteMicDeviceUIDKey) }
    }
    @Published var remoteMicAutoReceive: Bool {
        didSet {
            defaults?.set(remoteMicAutoReceive, forKey: Self.remoteMicAutoReceiveKey)
            if remoteMicAutoReceive {
                userStoppedReceiverForPID = nil
                maybeAutoStartReceiver()
            }
        }
    }
    @Published var remoteMicAutoStop: Bool {
        didSet { defaults?.set(remoteMicAutoStop, forKey: Self.remoteMicAutoStopKey) }
    }
    @Published var remoteMicHotKeyEnabled: Bool {
        didSet { defaults?.set(remoteMicHotKeyEnabled, forKey: Self.remoteMicHotKeyEnabledKey) }
    }
    var isRemoteMicRunning: Bool { remoteMicActive || remoteMicStandby }
    var isRemoteMicKeySet: Bool { remoteMicKeyFingerprint != nil }
    var isRemoteMicAdminMode: Bool { runner.mode == .admin }
    private let micSender = RemoteMicSender()
    private let micReceiver = RemoteMicReceiver()
    private var remoteMicKey: RemoteMicKey? = nil
    private var remoteMicStartedRole: String? = nil
    private var remoteMicStartedPID: Int? = nil
    private var userStoppedReceiverForPID: Int? = nil
    private var sleepObserver: NSObjectProtocol?
    private var lockObserver: NSObjectProtocol?

    let statusPath: String
    let airPlayPlistPath: String
    private let runner: CtlRunner
    private let defaults: UserDefaults?
    private var timer: Timer?
    private let logWindow = LogWindow()

    /// 読み取りの間隔 (秒)。書き手は 5 秒ごとに書く。
    static let pollInterval: TimeInterval = 2
    /// 記録の末尾として読む行数。
    static let logLines = 200

    init(options: Options, defaults: UserDefaults? = nil, initialAirPlayLinkEnabled: Bool? = nil) {
        statusPath = options.statusPath
        airPlayPlistPath = options.airPlayPlistPath
        runner = options.runner
        let resolvedDefaults = defaults ?? (options.runner.mode == .admin ? .standard : nil)
        self.defaults = resolvedDefaults
        evaluation = evaluate(readStatusSource(path: options.statusPath), now: Date())
        airPlaySetting = readAirPlaySetting(path: options.airPlayPlistPath)
        airPlayLinkEnabled = initialAirPlayLinkEnabled ?? (resolvedDefaults?.bool(forKey: Self.airPlayLinkKey) ?? false)
        remoteMicTargetIP = resolvedDefaults?.string(forKey: Self.remoteMicTargetIPKey) ?? ""
        let savedSR = resolvedDefaults?.integer(forKey: Self.remoteMicSampleRateKey) ?? 0
        if let u = UInt32(exactly: savedSR), RemoteMicConstants.supportedSampleRates.contains(u) {
            remoteMicSampleRate = u
        } else {
            remoteMicSampleRate = RemoteMicConstants.defaultSampleRate
        }
        if let d = resolvedDefaults, d.object(forKey: Self.remoteMicVoiceProcKey) != nil {
            remoteMicVoiceProcessing = d.bool(forKey: Self.remoteMicVoiceProcKey)
        } else {
            remoteMicVoiceProcessing = true
        }
        remoteMicDeviceUID = resolvedDefaults?.string(forKey: Self.remoteMicDeviceUIDKey) ?? RemoteMicConstants.defaultVirtualDeviceUID
        remoteMicAutoReceive = resolvedDefaults?.bool(forKey: Self.remoteMicAutoReceiveKey) ?? false
        if let d = resolvedDefaults, d.object(forKey: Self.remoteMicAutoStopKey) != nil {
            remoteMicAutoStop = d.bool(forKey: Self.remoteMicAutoStopKey)
        } else {
            remoteMicAutoStop = true
        }
        remoteMicHotKeyEnabled = resolvedDefaults?.bool(forKey: Self.remoteMicHotKeyEnabledKey) ?? false
        if options.runner.mode == .admin {
            if let k = RemoteMicKeyStore.load() {
                remoteMicKey = k
                remoteMicKeyFingerprint = String(k.hexString.prefix(8))
            }
            remoteMicDevices = RemoteMicAudioDevices.listVirtualLoopbackDevices()
            setupRemoteMicCallbacks()
            maybeAutoStartReceiver()
        }
        refreshLogin(note: "")
    }

    deinit {
        if let o = sleepObserver { NSWorkspace.shared.notificationCenter.removeObserver(o) }
        if let o = lockObserver { DistributedNotificationCenter.default().removeObserver(o) }
    }

    func start() {
        let t = Timer(timeInterval: Self.pollInterval, repeats: true) { [weak self] _ in self?.refresh() }
        t.tolerance = 0.3
        RunLoop.main.add(t, forMode: .common) // パネルを開いている間 (メニューの追跡中) も止めない
        timer = t
    }

    /// 公開用の状態ファイルを読み直す (1KB 未満のローカルのファイルなので、画面のスレッドで読む)。
    func refresh() {
        let ev = evaluate(readStatusSource(path: statusPath), now: Date())
        // 反映待ちの解消は、ここだけで行う (新しい公開状態で一致を観測したとき。一度解消したら、作り直さない)。
        // 編集中の内容 (draft*) には触れない。
        var p = pending
        if p.observe(ev) { pending = p }
        var pm = pendingMTU
        if pm.observe(ev) { pendingMTU = pm }
        // 切り替えの反映待ちの解消も、ここだけ (切り替えの完了より後に書かれた新しい running で、名前の一致を観測したとき)
        var sw = pendingSwitch
        sw.observe(ev)
        if sw != pendingSwitch { pendingSwitch = sw }
        if ev != evaluation { evaluation = ev }
        // AirPlay の設定値 (小さいローカルのファイル)。読むだけで、ここから設定を書き換えることはしない
        let ap = readAirPlaySetting(path: airPlayPlistPath)
        if ap != airPlaySetting { airPlaySetting = ap }
        // VPN が接続中でなくなった場合、または役割・デーモン PID が変わった場合、稼働中・待機中のリモートマイクを即座に自動停止
        if remoteMicActive || remoteMicStandby {
            let roleChanged = (remoteMicStartedRole != nil && ev.status?.role != remoteMicStartedRole)
            let pidChanged = (remoteMicStartedPID != nil && ev.status?.pid != remoteMicStartedPID)
            if !remoteMicAllowedByVPN(ev) || roleChanged || pidChanged {
                stopRemoteMic(reason: .vpnDisconnected, detail: "VPN 状態または役割が変わったためリモートマイクを停止しました")
            }
        }
        maybeAutoStartReceiver()
    }

    // ------------------------------------------------------------ 結果の出し先と、見ていない失敗

    /// 利用者が見ているタブを入れる (パネルのウィンドウを閉じた・最小化したら nil)。見ているタブの、見ていない失敗の印を消す。
    func setViewing(_ tab: PanelTab?) {
        viewing = tab
        guard let tab = tab else { return }
        var u = unseen
        u.viewed(tab)
        if u != unseen { unseen = u }
    }

    /// 操作を始める: 実行中の表示を出し、前の結果を消して、結果の出し先を決める。
    /// 消す結果が、まだ見ていない失敗なら、消す前に写して残す (見落とされたまま消えないように)。
    private func beginOperation(_ title: String, tab: PanelTab) {
        unseen.operationStarted(previousMessage: message, wasError: messageIsError, tab: messageTab)
        busy = title
        message = ""
        messageTab = tab
    }

    /// 操作の結果 (message / messageIsError) を入れたあとに呼ぶ。失敗で、そのタブを開いていなければ、印を付ける。
    private func resultArrived() {
        unseen.resultArrived(tab: messageTab, failed: messageIsError && !message.isEmpty, viewing: viewing)
    }

    // ------------------------------------------------------------ 操作 (利用者がボタンを押したときだけ)

    func perform(_ action: CtlAction) {
        guard busy == nil else { return }
        beginOperation(action.title, tab: .status)
        let runner = self.runner
        let syncAirPlay = self.airPlayLinkEnabled
        DispatchQueue.global(qos: .userInitiated).async {
            let r = runner.run(action, syncAirPlay: syncAirPlay)
            DispatchQueue.main.async {
                self.busy = nil
                self.messageIsError = !r.ok && !r.cancelled
                if r.ok {
                    self.tunnelOps.record(action, at: Date())
                    let out = r.output.isEmpty ? "" : "\n\(r.output)"
                    switch r.airplay {
                    case nil:
                        self.message = "\(action.title): 実行した" + out
                    case .on?:
                        self.message = "\(action.title): 実行した。AirPlay 連動の設定をオンにした" + out
                    case .off?:
                        self.message = "\(action.title): 実行した。AirPlay 連動の設定をオフにした (削除した)" + out
                    case let failed?:
                        // トンネルの操作は成功したが、設定は合わせられなかった。成功として黙って流さない
                        self.messageIsError = true
                        self.message = "\(action.title)は実行したが、AirPlay 連動の設定に失敗した: \(failed.problem)。下の「AirPlay 連動」の欄で今の設定を確かめる" + out
                    }
                } else if r.cancelled {
                    self.message = "\(action.title): \(r.output)"
                } else {
                    self.message = "\(action.title)に失敗した:\n\(r.output)"
                }
                self.resultArrived()
                self.refresh() // 続きは定期の読み取りが追う (書き手が次に書くまで、最大 5 秒は前の内容のまま)
            }
        }
    }

    /// 記録の末尾を読み直して、「ログ」のタブに出す (呼ぶのは、そのタブのボタンだけ。自動では読み直さない)。
    func showLog() {
        guard busy == nil else { return }
        beginOperation("記録の読み取り", tab: .log)
        let runner = self.runner
        DispatchQueue.global(qos: .userInitiated).async {
            let r = runner.log(lines: Self.logLines)
            DispatchQueue.main.async {
                self.busy = nil
                if r.ok {
                    self.messageIsError = false
                    self.logText = r.output.isEmpty ? "(記録は空)" : r.output
                    self.logReadAt = Date()
                } else {
                    self.messageIsError = !r.cancelled
                    self.message = r.cancelled ? "記録: \(r.output)" : "記録を読めない:\n\(r.output)"
                }
                self.resultArrived()
            }
        }
    }

    /// 読み込んである記録を、幅の広い別のウィンドウに出す (読み直しはしない。管理者の確認も出ない)。
    func openLogWindow() {
        guard let text = logText, let at = logReadAt else { return }
        logWindow.show(text: text, readAt: at)
    }

    // ------------------------------------------------------------ 設定の編集 (利用者がボタンを押したときだけ)

    /// 設定を編集できない理由 (編集できるなら空)。プロファイルの切り替えが成功して、反映をまだ確認できていない間は、
    /// 編集も適用もさせない: 画面の公開値は切り替える前のプロファイルのもので、適用は切り替えたあとのプロファイルを
    /// 書き換えるため (公開値が切り替え先のものになったことを、切り替えの反映の確認で確かめてから)。
    var editBlockNote: String {
        guard let t = pendingSwitch.target else { return "" }
        return "プロファイル \(t) への切り替えの反映を確認できるまで、設定は編集できない (上の値は、切り替える前のプロファイルのものの可能性がある。適用は、切り替えたあとのプロファイルを書き換える)。"
    }

    /// 編集を始める。編集の元は、同じ種類・同じプロファイルの保存済みの値 (適用が成功して、まだ反映を確認できていない値) が
    /// あればそれ、無ければ公開値、それも読めなければ空から (PendingSettings.editStart)。公開値を元にしないのは、反映待ちの間に
    /// もう一度編集すると、直前に適用した変更を次の適用が元に戻してしまうため。
    /// 編集の内容は、その時点のプロファイルに結び付ける (draftProfile)。
    func beginEdit() {
        guard busy == nil, pendingSwitch.target == nil, let start = pending.editStart(evaluation) else { return }
        draftErrors = []
        switch start.kind {
        case .endpoints: draftRows = start.rows.map { DraftRow($0) }
        case .listen: draftPort = start.port
        }
        draftBasis = start.basis
        draftProfile = start.profile
        draftKind = start.kind
    }

    func cancelEdit() {
        draftKind = nil
        draftProfile = nil
        draftErrors = []
    }

    func addRow() {
        if draftRows.count < maxEndpoints { draftRows.append(DraftRow()) }
    }

    func removeRow(_ id: UUID) {
        draftRows.removeAll { $0.id == id }
    }

    /// 並べ替え: 1 つ上 (delta = -1) か 1 つ下 (delta = 1) と入れ替える。
    func moveRow(_ id: UUID, by delta: Int) {
        guard let i = draftRows.firstIndex(where: { $0.id == id }) else { return }
        let j = i + delta
        guard draftRows.indices.contains(j) else { return }
        draftRows.swapAt(i, j)
    }

    /// 編集した内容を検査し、通ったものだけを root 側 (lovyanvpnctl set-endpoints / set-listen) へ渡す。
    /// 弾いた場合は、理由を出して何も実行しない (管理者の確認も出さない)。成功しても、再起動はしない。
    /// 編集の対象のプロファイルが、今のプロファイルと違う場合 (切り替えの反映待ちの間を含む) も、実行しない:
    /// 適用は root 側の今の有効なプロファイルを書き換えるので、別のプロファイルを、前のプロファイルの値で上書きしてしまう。
    func applySettings() {
        guard busy == nil, let kind = draftKind else { return }
        if !editBlockNote.isEmpty {
            draftErrors = [editBlockNote]
            return
        }
        let target = draftProfile
        let now = publishedProfile(evaluation)
        if now != target {
            let was = target.map { "プロファイル \($0)" } ?? "プロファイルの項目が無い状態"
            let cur = now.map { "プロファイル \($0)" } ?? "確認できない (公開用の状態に、プロファイルの名前が無い・読めない)"
            draftErrors = ["この編集は\(was)の値を元に始めたが、今は\(cur)。適用すると別のプロファイルを書き換えるおそれがあるので、適用しない (取り消して、編集し直す)"]
            return
        }
        let setting: CtlSetting
        switch kind {
        case .endpoints:
            switch validateEndpoints(draftRows.map { EndpointRow(host: $0.host, port: $0.port) }) {
            case .failure(let r): draftErrors = r.reasons; return
            case .success(let v): setting = .endpoints(v)
            }
        case .listen:
            switch validateListenPort(draftPort) {
            case .failure(let r): draftErrors = r.reasons; return
            case .success(let v): setting = .listen(v)
            }
        }
        draftErrors = []
        beginOperation(setting.title, tab: .settings)
        let runner = self.runner
        DispatchQueue.global(qos: .userInitiated).async {
            let r = runner.apply(setting)
            DispatchQueue.main.async {
                self.busy = nil
                self.messageIsError = !r.ok && !r.cancelled
                if r.ok {
                    self.pending.recordApplied(setting, profile: target)
                    self.draftKind = nil
                    self.draftProfile = nil
                    self.message = "\(setting.title): 成功した。再起動すると反映されます (「状態」タブの「再起動」ボタン。自動では再起動しない)"
                        + (r.output.isEmpty ? "" : "\n\(r.output)")
                } else if r.cancelled {
                    self.message = "\(setting.title): \(r.output)"
                } else {
                    self.message = "\(setting.title)に失敗した:\n\(r.output)" // root 側の出力 (理由) をそのまま出す
                }
                self.resultArrived()
                if r.ok { self.refresh() } // 適用した値が公開値と同じ (何も変わらない適用) なら、ここで反映待ちが解消する
            }
        }
    }

    /// 保存済みの値の案内 (反映待ちが無ければ空)。「まだ反映されていない」と「現在は確認できない」を分けて出す。
    var pendingNote: String { pending.note(evaluation) }
    var pendingMTUNote: String { pendingMTU.note(evaluation) }

    // ------------------------------------------------------------ MTU の編集 (initiator 専用)

    func beginEditMTU() {
        guard busy == nil, pendingSwitch.target == nil, evaluation.status?.role == "initiator" else { return }
        draftMTUErrors = []
        let now = publishedProfile(evaluation)
        if case .mtu(let v)? = pendingMTU.saved, pendingMTU.profile == now {
            draftMTU = String(v.mtu)
        } else if let cur = evaluation.status?.mtuValue {
            draftMTU = String(cur)
        } else {
            draftMTU = String(defaultMTU)
        }
        draftMTUProfile = now
        editingMTU = true
    }

    func selectMTUPreset(_ mtu: Int) {
        draftMTU = String(mtu)
        draftMTUErrors = []
    }

    func cancelEditMTU() {
        editingMTU = false
        draftMTUProfile = nil
        draftMTUErrors = []
    }

    func applyMTU() {
        guard busy == nil, editingMTU else { return }
        if !editBlockNote.isEmpty {
            draftMTUErrors = [editBlockNote]
            return
        }
        let target = draftMTUProfile
        let now = publishedProfile(evaluation)
        if now != target {
            let was = target.map { "プロファイル \($0)" } ?? "プロファイルの項目が無い状態"
            let cur = now.map { "プロファイル \($0)" } ?? "確認できない (公開用の状態に、プロファイルの名前が無い・読めない)"
            draftMTUErrors = ["この編集は\(was)の値を元に始めたが、今は\(cur)。適用すると別のプロファイルを書き換えるおそれがあるので、適用しない (取り消して、編集し直す)"]
            return
        }
        let validated: ValidatedMTU
        switch validateMTU(draftMTU) {
        case .failure(let r):
            draftMTUErrors = r.reasons
            return
        case .success(let v):
            validated = v
        }
        draftMTUErrors = []
        let setting: CtlSetting = .mtu(validated)
        beginOperation(setting.title, tab: .settings)
        let runner = self.runner
        DispatchQueue.global(qos: .userInitiated).async {
            let r = runner.apply(setting)
            DispatchQueue.main.async {
                self.busy = nil
                self.messageIsError = !r.ok && !r.cancelled
                if r.ok {
                    self.pendingMTU.recordApplied(setting, profile: target)
                    self.editingMTU = false
                    self.draftMTUProfile = nil
                    self.message = "\(setting.title): 成功した。再起動すると反映されます (「状態」タブの「再起動」ボタン。自動では再起動しない)"
                        + (r.output.isEmpty ? "" : "\n\(r.output)")
                } else if r.cancelled {
                    self.message = "\(setting.title): \(r.output)"
                } else {
                    self.message = "\(setting.title)に失敗した:\n\(r.output)"
                }
                self.resultArrived()
                if r.ok { self.refresh() }
            }
        }
    }

    // ------------------------------------------------------------ プロファイル (利用者がボタンを押したときだけ)

    /// 追加・名前の変更の入力中の種類。
    enum ProfileEdit: Equatable {
        case add
        case rename(String)   // 変える前の名前
    }

    /// 一覧の行 (画面と --dump が同じ関数で作る)。
    var profileRowList: [ProfileRow] { profileRows(profilesInfo(evaluation), evaluation, pendingTarget: pendingSwitch.target) }

    /// 切り替えの案内 (切り替え待ち・反映済み。無ければ空)。
    var switchNote: String { pendingSwitch.note(evaluation) }

    /// プロファイルの操作を 1 つ実行する (画面のスレッドの外で)。done は、画面のスレッドで、busy を戻したあとに呼ぶ。
    private func runProfileOp(title: String, work: @escaping (CtlRunner) -> CtlResult, onSuccess: @escaping (CtlResult) -> String) {
        beginOperation(title, tab: .status)
        profileErrors = []
        pendingSwitch.clearConfirmed()
        let runner = self.runner
        DispatchQueue.global(qos: .userInitiated).async {
            let r = work(runner)
            DispatchQueue.main.async {
                self.busy = nil
                self.messageIsError = !r.ok && !r.cancelled
                if r.ok {
                    self.message = "\(title): " + onSuccess(r) + (r.output.isEmpty ? "" : "\n\(r.output)")
                } else if r.cancelled {
                    self.message = "\(title): \(r.output)"
                } else {
                    self.message = "\(title)に失敗した:\n\(r.output)" // root 側の出力 (理由) をそのまま出す
                }
                self.resultArrived()
                self.refresh()
            }
        }
    }

    /// 有効なプロファイルを切り替える (lovyanvpnctl switch。root 側が再起動まで行う)。
    /// 成功しても、ここでは「反映済み」としない: 切り替えの完了より後に書かれた公開状態で、名前の一致を観測してから。
    func switchProfile(_ name: String) {
        guard busy == nil else { return }
        guard case .success(let v) = validateProfileName(name) else { return } // 一覧に出すのは検査を通る名前だけ
        let op = ProfileOp.switchTo(v)
        runProfileOp(title: op.title, work: { $0.profile(op) }, onSuccess: { _ in
            self.pendingSwitch.recordSwitched(v, at: Date())
            // 編集中の内容と、保存済みで未反映の値は、切り替える前のプロファイルのもの。切り替えが成功したら、どちらも
            // 使わない (適用は、これ以降、切り替えたあとのプロファイルを書き換える)。失敗・取り消しでは、ここを通らず、残る。
            var note = "root 側は成功を返した。反映は、公開用の状態で確かめてから下に出す (数秒かかる)"
            if self.draftKind != nil {
                self.cancelEdit()
                note += "\n編集中だった設定の内容は破棄した (切り替える前のプロファイルの値を元にしていたため。反映を確認してから、編集し直す)"
            }
            if self.pending.saved != nil {
                note += "\n保存済みで未反映だった設定の案内は消した (切り替える前のプロファイルに保存した値。そのプロファイルには保存されている)"
            }
            self.pending.profileSwitched()
            self.pendingMTU.profileSwitched()
            self.editingMTU = false
            self.draftMTUProfile = nil
            self.draftMTUErrors = []
            return note
        })
    }

    /// プロファイルを消す (lovyanvpnctl remove-profile)。有効なもの・切り替え待ちの先は、ここで断る (root 側も断る)。
    func removeProfile(_ name: String) {
        guard busy == nil else { return }
        guard let row = profileRowList.first(where: { $0.name == name }), row.canRemove, case .success(let v) = validateProfileName(name) else { return }
        if profileEdit == .rename(name) { cancelProfileEdit() }
        let op = ProfileOp.remove(v)
        runProfileOp(title: op.title, work: { $0.profile(op) }, onSuccess: { _ in "成功した。一覧は、次の読み取り (数秒以内) で更新される" })
    }

    func beginAddProfile() {
        guard busy == nil else { return }
        profileEdit = .add
        profileNameDraft = ""
        profileJSON = nil
        profileErrors = []
    }

    func beginRenameProfile(_ name: String) {
        guard busy == nil else { return }
        profileEdit = .rename(name)
        profileNameDraft = name
        profileJSON = nil
        profileErrors = []
    }

    /// 入力をやめる。貼り付けた内容 (事前共有鍵を含む) も、持ち続けない。
    func cancelProfileEdit() {
        profileEdit = nil
        profileNameDraft = ""
        profileJSON = nil
        profileErrors = []
    }

    /// クリップボードの文字列を、追加する内容として読み込む (欄に打ち込ませない: 引用符の自動置換などで内容が変わらない
    /// ようにし、事前共有鍵を画面に出さない)。読み込んだ内容は変えずに、そのまま root 側へ渡す。
    func pasteProfileJSON() {
        loadProfileJSON(NSPasteboard.general.string(forType: .string))
    }

    /// 追加する内容を受け取る (試験は、クリップボードの代わりにこれを直接呼ぶ)。
    func loadProfileJSON(_ text: String?) {
        guard profileEdit == .add else { return }
        guard let text = text, !text.isEmpty else {
            profileJSON = nil
            profileErrors = ["クリップボードに文字列が無い (プロファイルの JSON をコピーしてから押す)"]
            return
        }
        profileJSON = text
        profileErrors = []
    }

    /// 追加する内容の要約 (値は出さない)。読み込んでいなければ空。
    var profileJSONNote: String { profileJSON.map(profileJSONSummary) ?? "" }

    /// 入力中の追加・名前の変更を実行する。名前はアプリ側でも検査し、通ったものだけを渡す。
    /// 弾いた場合は、理由を出して何も実行しない (管理者の確認も出さない)。
    func applyProfileEdit() {
        guard busy == nil, let edit = profileEdit else { return }
        let name: ValidatedProfileName
        switch validateProfileName(profileNameDraft) {
        case .failure(let r): profileErrors = r.reasons; return
        case .success(let v): name = v
        }
        switch edit {
        case .add:
            guard let json = profileJSON else { profileErrors = ["追加する内容 (JSON) を読み込んでいない (「クリップボードから読み込む」)"]; return }
            if let why = profileJSONProblem(json) { profileErrors = [why]; return }
            if profilesInfo(evaluation).names.contains(name.name) { profileErrors = ["プロファイル \(name.name) は既に在る (別の名前にする)"]; return }
            let title = "プロファイルの追加"
            runProfileOp(title: title, work: { $0.addProfile(name, json: json) }, onSuccess: { _ in
                self.cancelProfileEdit() // 成功したら、貼り付けた内容を持ち続けない
                return "成功した。一覧は、次の読み取り (数秒以内) で更新される。使うには「切り替え」"
            })
        case .rename(let old):
            guard case .success(let from) = validateProfileName(old) else { return }
            if from == name { profileErrors = ["新しい名前が、今の名前と同じ"]; return }
            if profilesInfo(evaluation).names.contains(name.name) { profileErrors = ["プロファイル \(name.name) は既に在る (別の名前にする)"]; return }
            let op = ProfileOp.rename(from: from, to: name)
            runProfileOp(title: op.title, work: { $0.profile(op) }, onSuccess: { _ in
                self.pendingSwitch.renamed(from: from, to: name)
                self.cancelProfileEdit()
                return "成功した。一覧は、次の読み取り (数秒以内) で更新される (有効なプロファイルの名前を変えた場合、動いているサービスの表示は、再起動するまで古い名前のまま)"
            })
        }
    }

    // ------------------------------------------------------------ AirPlay 連動 (利用者がボタンを押したときだけ)

    /// このアプリからの開始・停止・再起動のうち、成功したものの時刻と、操作の直後に公開状態の更新を待つ長さ (秒)。
    /// 操作の直後は、公開用の状態がまだ前の内容 (開始の直後なら「停止」の記録) なので、設定とのずれに見える。
    /// 操作より前に書かれた公開状態では、ずれと判定せず、同期も出さない (開始のあとに「設定を削除する」同期を勧めない)。
    /// 待ちの長さは、出す文を変えるだけ (待っている → 現在は確認できない)。過ぎても、古い記録から同期の向きは決めない
    /// (判定は Core の airPlayLink)。
    private var tunnelOps = TunnelOps()
    var settleSeconds: TimeInterval = airPlaySettleSeconds

    /// AirPlay 連動の欄の内容 (トンネルの状態・今の設定値・今の時刻・このアプリからの操作の履歴から)。
    var airPlay: AirPlayLink {
        airPlayLink(evaluation, setting: airPlaySetting, now: Date(), ops: tunnelOps, settle: settleSeconds)
    }

    /// 設定を、今のトンネルの状態に合わせ直す (連動オンかつずれがあるときだけ。向きは、ボタンに出しているもの)。
    /// 呼ぶのは「同期する」ボタンだけ (ずれを見つけても、自動では実行しない)。
    func syncAirPlay() {
        guard airPlayLinkEnabled, busy == nil, let on = airPlay.syncTo else { return }
        runAirPlaySync(on: on, title: "AirPlay 連動の同期")
    }

    /// 連動オフのときに残っている AirPlay 設定 (forceAirPlay2NTP) だけを削除する。
    func removeAirPlaySetting() {
        guard busy == nil, airPlaySetting == .on else { return }
        runAirPlaySync(on: false, title: "AirPlay 設定の削除")
    }

    private func runAirPlaySync(on: Bool, title: String) {
        beginOperation(title, tab: .status)
        let runner = self.runner
        DispatchQueue.global(qos: .userInitiated).async {
            let r = runner.syncAirPlay(on: on)
            DispatchQueue.main.async {
                self.busy = nil
                self.messageIsError = !r.ok && !r.cancelled
                let out = r.output.isEmpty ? "" : "\n\(r.output)"
                if r.ok {
                    self.message = "\(title): 設定を\(on ? "オンにした" : "オフにした (削除した)")" + out
                } else if r.cancelled {
                    self.message = "\(title): \(r.output)"
                } else if let outcome = r.airplay {
                    self.message = "\(title)に失敗した: \(outcome.problem)" + out
                } else {
                    self.message = "\(title)に失敗した:" + out
                }
                self.resultArrived()
                self.refresh()
            }
        }
    }

    // ------------------------------------------------------------ ログイン時に開く

    /// 登録する (on) / 登録を外す (off)。承認待ち (登録済みで許可が無い) からも、外すほうを選べる。
    func setLogin(_ on: Bool) {
        do {
            if on {
                try SMAppService.mainApp.register()
            } else {
                try SMAppService.mainApp.unregister()
            }
            refreshLogin(note: on ? "登録した" : "登録を外した")
        } catch {
            refreshLogin(note: (on ? "登録できない: " : "登録を外せない: ") + error.localizedDescription)
        }
    }

    /// システム設定のログイン項目を開く (承認待ちのときに、許可する場所へ案内する)。
    func openLoginSettings() {
        SMAppService.openSystemSettingsLoginItems()
    }

    /// ログイン項目の今の状態を macOS から取り直す。許可・無効化はシステム設定の側で変わるので、操作の直後だけでなく、
    /// パネルを開くときと、アプリが前面に戻るときにも呼ぶ (AppDelegate)。note は、直前の操作の結果 (無ければ空)。
    func refreshLogin(note: String = "") {
        let state: LoginItemState
        switch SMAppService.mainApp.status {
        case .enabled: state = .enabled
        case .requiresApproval: state = .requiresApproval
        case .notRegistered: state = .notRegistered
        case .notFound: state = .notFound
        @unknown default: state = .unknown
        }
        let text = loginItemNote(state, note: note)
        if state != loginState { loginState = state }
        if text != loginNote { loginNote = text }
    }

    // ------------------------------------------------------------ リモートマイク連携

    private func setupRemoteMicCallbacks() {
        micSender.onUpdate = { [weak self] st in
            guard let self else { return }
            self.remoteMicState = st.state
            self.remoteMicActive = (st.state == .connecting || st.state == .active)
            self.remoteMicStandby = (st.state == .standby)
            self.remoteMicLevel = st.inputLevel
            self.remoteMicMuted = st.muted
            if case .error(let msg) = st.state {
                self.remoteMicDetail = msg
            } else {
                self.remoteMicDetail = st.detail
            }
        }
        micReceiver.onUpdate = { [weak self] st in
            guard let self else { return }
            self.remoteMicState = st.state
            self.remoteMicActive = (st.state == .active)
            self.remoteMicStandby = (st.state == .standby)
            self.remoteMicExternalDemand = st.externalInputActive
            self.remoteMicPeerStandby = st.peerStandbyConnected
            self.remoteMicLevel = st.outputLevel
            if case .error(let msg) = st.state {
                self.remoteMicDetail = msg
            } else {
                self.remoteMicDetail = st.detail
            }
        }
        // スリープ・画面ロック時は送信側マイクと自動連動待機を即座に解放する (自動再開しない)
        sleepObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.willSleepNotification, object: nil, queue: .main
        ) { [weak self] _ in
            guard let self, self.micSender.isRunning else { return }
            self.stopRemoteMic(reason: .sleepOrWake, detail: "スリープのためマイク送信・待機を停止しました")
        }
        lockObserver = DistributedNotificationCenter.default().addObserver(
            forName: Notification.Name("com.apple.screenIsLocked"), object: nil, queue: .main
        ) { [weak self] _ in
            guard let self, self.micSender.isRunning else { return }
            self.stopRemoteMic(reason: .screenLocked, detail: "画面ロックのためマイク送信・待機を停止しました")
        }
    }

    private func maybeAutoStartReceiver() {
        guard runner.mode == .admin,
              remoteMicAutoReceive,
              evaluation.status?.role == "responder",
              remoteMicAllowedByVPN(evaluation),
              remoteMicKey != nil,
              !remoteMicActive,
              !remoteMicStandby else { return }
        if case .error = remoteMicState { return }
        if let stoppedPID = userStoppedReceiverForPID, stoppedPID == evaluation.status?.pid {
            return
        }
        refreshRemoteMicDevices()
        guard remoteMicDevices.contains(where: { $0.uid == remoteMicDeviceUID }) else { return }
        startRemoteMic()
    }

    func refreshRemoteMicDevices() {
        // 仮想デバイスのみ列挙。保存済み UID が見つからない場合でも勝手に別機器へ差し替えない。
        remoteMicDevices = RemoteMicAudioDevices.listVirtualLoopbackDevices()
    }

    /// 共有鍵を新規生成して Keychain へ保存し、成功時のみコピー用の hex 文字列を返す。
    @discardableResult
    func generateRemoteMicKey() -> String? {
        guard runner.mode == .admin else {
            remoteMicDetail = "テストモードでは共有鍵を保存できません"
            return nil
        }
        guard !isRemoteMicRunning else {
            remoteMicDetail = "稼働中・待機中は共有鍵を変更できません (先に停止してください)"
            return nil
        }
        let key = RemoteMicKey.generate()
        guard RemoteMicKeyStore.save(key) else {
            remoteMicDetail = "共有鍵をファイルへ保存できませんでした"
            return nil
        }
        remoteMicKey = key
        remoteMicKeyFingerprint = String(key.hexString.prefix(8))
        remoteMicDetail = "新しい共有鍵を生成・保存しました (相手の Mac にも同じ鍵を登録してください)"
        return key.hexString
    }

    /// 貼り付けた 64 文字 hex の共有鍵を検証・保存する。
    func saveRemoteMicKey(hex: String) -> Bool {
        guard runner.mode == .admin else {
            remoteMicDetail = "テストモードでは共有鍵を保存できません"
            return false
        }
        guard !isRemoteMicRunning else {
            remoteMicDetail = "稼働中・待機中は共有鍵を変更できません (先に停止してください)"
            return false
        }
        guard let key = RemoteMicKey(hex: hex) else {
            remoteMicDetail = "共有鍵は 64 文字の 16 進数 (32 バイト) で入力してください"
            return false
        }
        guard RemoteMicKeyStore.save(key) else {
            remoteMicDetail = "共有鍵をファイルへ保存できませんでした"
            return false
        }
        remoteMicKey = key
        remoteMicKeyFingerprint = String(key.hexString.prefix(8))
        remoteMicDetail = "共有鍵を保存しました (先頭: \(remoteMicKeyFingerprint ?? ""))"
        return true
    }

    func currentRemoteMicKeyHex() -> String? {
        remoteMicKey?.hexString
    }

    func resolvedRemoteMicTargetIP() -> String {
        let trimmed = remoteMicTargetIP.trimmingCharacters(in: .whitespacesAndNewlines)
        if !trimmed.isEmpty { return trimmed }
        return discoverTunnelIPv4s().first?.defaultResponderIP ?? "10.99.1.1"
    }

    func startRemoteMic() {
        guard runner.mode == .admin else {
            remoteMicState = .error("テストモードではリモートマイクを開始できません")
            remoteMicDetail = "テストモードではリモートマイクを開始できません"
            return
        }
        guard remoteMicAllowedByVPN(evaluation) else {
            remoteMicState = .error("VPN が接続中ではないため開始できません")
            remoteMicDetail = "VPN が接続中ではないため開始できません"
            return
        }
        guard let key = remoteMicKey else {
            remoteMicState = .error("先に共有鍵を生成または登録してください")
            remoteMicDetail = "先に共有鍵を生成または登録してください"
            return
        }
        let role = evaluation.status?.role ?? ""
        guard role == "responder" || role == "initiator" else {
            let msg = "VPN の役割 (initiator/responder) を確認できないため開始できません"
            remoteMicState = .error(msg)
            remoteMicDetail = msg
            return
        }
        remoteMicStartedRole = role
        remoteMicStartedPID = evaluation.status?.pid
        if role == "responder" {
            userStoppedReceiverForPID = nil
            refreshRemoteMicDevices()
            guard remoteMicDevices.contains(where: { $0.uid == remoteMicDeviceUID }) else {
                let msg = "選択中の仮想マイク (\(remoteMicDeviceUID)) が見つかりません。ドライバ導入または出力先を選択してください"
                remoteMicState = .error(msg)
                remoteMicDetail = msg
                return
            }
            micReceiver.start(deviceUID: remoteMicDeviceUID, port: RemoteMicConstants.defaultPort, key: key)
        } else {
            let target = resolvedRemoteMicTargetIP()
            micSender.start(
                targetIP: target,
                port: RemoteMicConstants.defaultPort,
                key: key,
                sampleRate: remoteMicSampleRate,
                voiceProcessing: remoteMicVoiceProcessing,
                autoStopOnDemandEnd: remoteMicAutoStop
            )
        }
    }

    /// 送信側 (initiator) で自動連動待機モードに入る。接続先 (responder) 側で外部アプリが仮想マイクを開いたときだけ自動録音する。
    func startRemoteMicStandby() {
        guard runner.mode == .admin else {
            remoteMicState = .error("テストモードでは自動連動待機を開始できません")
            remoteMicDetail = "テストモードでは自動連動待機を開始できません"
            return
        }
        guard remoteMicAllowedByVPN(evaluation) else {
            remoteMicState = .error("VPN が接続中ではないため開始できません")
            remoteMicDetail = "VPN が接続中ではないため開始できません"
            return
        }
        guard let key = remoteMicKey else {
            remoteMicState = .error("先に共有鍵を生成または登録してください")
            remoteMicDetail = "先に共有鍵を生成または登録してください"
            return
        }
        guard evaluation.status?.role == "initiator" else {
            let msg = "自動連動待機は接続元 (initiator) でのみ利用できます"
            remoteMicState = .error(msg)
            remoteMicDetail = msg
            return
        }
        remoteMicStartedRole = "initiator"
        remoteMicStartedPID = evaluation.status?.pid
        let target = resolvedRemoteMicTargetIP()
        micSender.startStandby(
            targetIP: target,
            port: RemoteMicConstants.defaultPort,
            key: key,
            sampleRate: remoteMicSampleRate,
            voiceProcessing: remoteMicVoiceProcessing
        )
    }

    /// メニューバー右クリック / グローバルショートカット用のワンアクション切替。
    func toggleRemoteMicQuick() {
        if evaluation.status?.role == "responder" {
            if isRemoteMicRunning {
                stopRemoteMic()
            } else {
                startRemoteMic()
            }
        } else {
            if remoteMicActive {
                stopRemoteMic()
            } else {
                startRemoteMic()
            }
        }
    }

    /// 送信側 (initiator) の自動連動待機オン・オフをワンアクションで切り替える。
    func toggleRemoteMicStandbyQuick() {
        if remoteMicStandby || remoteMicActive {
            stopRemoteMic()
        } else {
            startRemoteMicStandby()
        }
    }

    func stopRemoteMic(reason: RemoteMicByeReason = .userStop, detail: String = "") {
        if reason == .userStop && evaluation.status?.role == "responder" {
            userStoppedReceiverForPID = evaluation.status?.pid
        }
        var stopping = false
        if micSender.isRunning {
            stopping = true
            micSender.stop(reason: reason, notifyPeer: true, detail: detail)
        }
        if micReceiver.isRunning {
            stopping = true
            micReceiver.stop(reason: reason, notifyPeer: true, detail: detail)
        }
        // 非同期停止中はコールバック完了まで状態を維持する (実機解放前に MIC 表示を消さない)
        if !stopping {
            remoteMicState = .idle
            remoteMicActive = false
            remoteMicStandby = false
            remoteMicExternalDemand = false
            remoteMicPeerStandby = false
            remoteMicLevel = 0
            if !detail.isEmpty { remoteMicDetail = detail }
        }
    }

    func toggleRemoteMicMute() {
        let next = !remoteMicMuted
        micSender.setMuted(next)
        remoteMicMuted = next
    }
}
