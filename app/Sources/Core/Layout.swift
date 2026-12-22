import Foundation

// パネルのタブの構成。画面 (Sources/App/PanelView.swift) は、ここの表を辿って欄を並べる
// (どの欄がどのタブに出るかを決めるのは、ここだけ。--dump-layout と試験も、同じ表を読む)。

/// パネルの上部のタブ。並びは、画面に出す順。
public enum PanelTab: String, CaseIterable {
    case status     // 開いたときの既定
    case settings
    case log

    public var title: String {
        switch self {
        case .status: return "状態"
        case .settings: return "設定"
        case .log: return "ログ"
        }
    }
}

/// パネルの欄。並びは、タブの中で上から出す順。
public enum PanelSection: String, CaseIterable {
    case health      // 接続状態の表示 (見出し・補足・役割ほかの行)
    case controls    // 開始・停止・再起動と、その結果
    case airPlay     // AirPlay 連動 (不一致の表示と、同期)
    case remoteMic   // リモートマイク連携 (既定オフ。initiator=送信、responder=受信)
    case profiles    // プロファイルの一覧・切り替え・追加・削除・名前の変更
    case settings    // 接続先・待ち受けポートの表示と編集
    case loginItem   // ログイン時に開く
    case appFooter   // 読んでいる状態ファイルの場所と、アプリの終了
    case log         // 記録の末尾

    public var tab: PanelTab {
        switch self {
        case .health, .controls, .airPlay, .remoteMic, .profiles: return .status
        case .settings, .loginItem, .appFooter: return .settings
        case .log: return .log
        }
    }
}

/// タブに出す欄 (上から順)。
public func panelSections(_ tab: PanelTab) -> [PanelSection] {
    PanelSection.allCases.filter { $0.tab == tab }
}

/// タブの見出し。attention は、そのタブに注意が要る表示 (panelTabAttention) があるとき。
/// 別のタブを開いている間も、見出しの印で気づけるようにする。
public func panelTabLabel(_ tab: PanelTab, attention: Bool) -> String {
    attention ? "\(tab.title) ⚠" : tab.title
}

/// タブの見出しに印を付けるか: AirPlay 連動の不一致 (「状態」のタブ) か、そのタブにまだ見ていない失敗の結果があるとき。
public func panelTabAttention(_ tab: PanelTab, airPlayMismatch: Bool, unseen: UnseenFailures) -> Bool {
    (tab == .status && airPlayMismatch) || unseen.marked(tab)
}

/// まだ見ていない失敗 (部分失敗を含む) の結果を、タブごとに覚える。
/// 操作の結果は、その操作があるタブにだけ出す。結果が届いたときに、そのタブを開いていなければ (別のタブを開いている・
/// パネルを閉じている)、利用者は失敗に気づけない。そのタブを開くまで、見出しに印を出し続ける。
/// 印を消すのは「そのタブを開いた」ときだけ (次の操作の開始・成功では消さない)。結果の文は 1 つしか持たないので、
/// 見ていない失敗の文は、次の操作が始まるときにここへ写して、そのタブに出し続ける。
public struct UnseenFailures: Equatable {
    /// 見ていない失敗の結果があるタブ。
    public private(set) var tabs: Set<PanelTab> = []
    /// 見られる前に、次の操作が始まった失敗の文 (古い順)。タブごとに、新しいほうから maxCarried 件まで持つ。
    public private(set) var carried: [PanelTab: [String]] = [:]
    /// 持ちきれずに省いた、古い失敗の件数。
    public private(set) var omitted: [PanelTab: Int] = [:]
    /// 写した文を、もう見たタブ (次の操作が始まるときに、写しを捨てる)。
    private var carriedSeen: Set<PanelTab> = []

    public static let maxCarried = 3

    public init() {}

    public func marked(_ tab: PanelTab) -> Bool { tabs.contains(tab) }

    /// 操作の結果が届いた。失敗で、そのタブを開いていなければ (viewing が別のタブか、パネルを閉じていて nil)、印を付ける。
    /// 成功・取り消しでは、印を付けないし、消しもしない (前の失敗を、まだ見ていないかもしれない)。
    public mutating func resultArrived(tab: PanelTab, failed: Bool, viewing: PanelTab?) {
        if failed && viewing != tab { tabs.insert(tab) }
    }

    /// 次の操作が始まる (結果の文は、このあと消される)。消される文が、まだ見ていない失敗なら、写して残す。
    /// 既に見た失敗の写しは、ここで捨てる (通常の結果の文と同じく、次の操作が始まるまで出す)。
    public mutating func operationStarted(previousMessage: String, wasError: Bool, tab: PanelTab) {
        for seen in carriedSeen {
            carried[seen] = nil
            omitted[seen] = nil
        }
        carriedSeen = []
        guard tabs.contains(tab), wasError, !previousMessage.isEmpty else { return }
        var list = carried[tab] ?? []
        list.append(previousMessage)
        if list.count > Self.maxCarried {
            omitted[tab, default: 0] += list.count - Self.maxCarried
            list.removeFirst(list.count - Self.maxCarried)
        }
        carried[tab] = list
    }

    /// タブを開いた (パネルが開いていて、そのタブを選んでいる)。印を消す。写した文は、次の操作が始まるまで出し続ける。
    public mutating func viewed(_ tab: PanelTab) {
        tabs.remove(tab)
        if carried[tab] != nil { carriedSeen.insert(tab) }
    }

    /// そのタブに出す、写した失敗の文 (無ければ nil)。
    public func carriedNote(_ tab: PanelTab) -> String? {
        guard let list = carried[tab], !list.isEmpty else { return nil }
        var text = "前の操作の失敗 (確認される前に、次の操作が始まった):\n" + list.joined(separator: "\n")
        if let n = omitted[tab], n > 0 { text += "\nほかに、確認されなかった失敗が \(n) 件ある (古いものは省いた)" }
        return text
    }
}

/// パネルのウィンドウを開くときに選ぶタブ。既定は「状態」。設定の編集中に閉じて開き直した場合だけ、「設定」に残す
/// (接続先を別のアプリから写している途中でウィンドウを閉じても、編集の欄を見失わないように)。
/// 開いたままのウィンドウを前面に出すだけのとき・最小化から戻すときは、タブを変えない (呼ばない)。
public func panelTabOnOpen(current: PanelTab, editingSettings: Bool) -> PanelTab {
    current == .settings && editingSettings ? .settings : .status
}

/// 利用者が見ているタブ (AppModel.viewing に入れる値)。ウィンドウが表示されていて、最小化されていない間は、選んでいるタブ。
/// 閉じている・最小化している間は nil。前面にあるか (ほかのウィンドウに隠れていないか) は問わない。
/// ポップオーバーだった頃は「開いている間は選んでいるタブ、閉じたら nil」。ウィンドウにした際に、同じ意味をこの条件へ読み替えた
/// (ウィンドウは、外を押しても閉じず、最小化できるため)。
public func panelViewing(shown: Bool, miniaturized: Bool, tab: PanelTab) -> PanelTab? {
    shown && !miniaturized ? tab : nil
}

/// パネルのウィンドウの中身の、既定の幅と高さ (pt)。どのタブも、通常の内容と、入力・編集の欄を開いた状態が、
/// この高さに収まる (タブの中身をスクロールさせない)。利用者は、ウィンドウの大きさを変えられる。
public let panelWidth: Double = 400
public let panelDefaultHeight: Double = 660
/// 利用者が縮められる下限 (pt)。これより小さくは、できない。
public let panelMinHeight: Double = 320
/// 「ログ」のタブの、記録を出す領域の高さ (pt)。ウィンドウを高くすると、この領域が伸びる (これより低くはならない)。
/// スクロールするのは、この領域の中だけ。
public let panelLogAreaHeight: Double = 380

/// ウィンドウを作るときの、中身の高さ。既定の高さを使い、画面に収まらない (小さい画面) ときは、収まる高さいっぱいまで。
/// available は、画面の使える領域に置けるウィンドウの、中身の高さの最大 (分からなければ nil)。
public func panelDefaultContentHeight(available: Double?) -> Double {
    guard let available = available, available > 0 else { return panelDefaultHeight }
    return min(panelDefaultHeight, available)
}
