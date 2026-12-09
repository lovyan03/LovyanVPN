import Foundation

// 適用が成功した設定の「反映待ち」の管理。画面 (Sources/App) から独立していて、Tests/ で確かめる。
//
// アプリが扱う値は 2 種類あり、分けて持つ:
//   - 公開値: 公開用の状態ファイルの endpoints / listen。動いているサービスが起動時に読んだ値 (Settings.swift)。
//   - 保存済みの値: このアプリからの適用が成功した値 (PendingSettings.saved)。設定ファイルには書かれたが、
//     サービスが読み直す (再起動する) までは公開値に現れない。設定ファイルそのものは root だけが読めるので、
//     アプリが知る保存済みの値は、これだけ。
//
// 決まり:
//   - 反映待ちの間に編集を始めるときは、保存済みの値を元にする (公開値を元にすると、直前に適用した変更を、
//     次の適用が元に戻してしまう。接続先の適用は、一覧の全体を書き換える)。
//   - 反映待ちは、信頼できる新しい公開状態で、保存済みの値と公開値の一致を観測した時点で解消する。
//     解消したあとは、公開値が別の値に変わっても、項目やファイルが無くなっても、作り直さない
//     (一度は反映された値で、そのあとの変化は別の変更によるもの。再起動しても、その値に戻る保証は無い)。
//   - 保存済みの値と編集中の値は、対象のプロファイル (適用・編集を始めた時点で公開用の状態に出ていた名前) に結び付ける。
//     設定の適用 (set-endpoints / set-listen) は、root 側の「今の有効なプロファイル」を書き換えるので、プロファイルを
//     切り替えたあとに、前のプロファイルの値を編集の元にしたり、そのまま適用したりすると、別のプロファイルを上書きする。
//       ・保存済みの値を編集の元にするのは、今の公開状態のプロファイルが、結び付けた名前と同じときだけ。
//       ・このアプリからの切り替えが成功したら、保存済みの値は捨てる (profileSwitched。切り替えは root 側がサービスを
//         起動し直すので、どのプロファイルの保存済みの値も、次に動くときには読まれている)。
//       ・新しい running が別のプロファイルを示したら、保存済みの値は捨てる (CLI での切り替えなど)。
//     プロファイルの項目が無い状態 (古いサービス) では、名前は nil 同士で一致する (従来どおり)。
//   - 反映の観測に使うのは「新しい running」だけ (PublicStatus.swift の解釈と同じ基準)。古い・先の時刻・読めない状態と、
//     停止の記録 (どれだけ前のものでも残る) は、一致していても観測に使わない。その間は「まだ反映されていない」ではなく
//     「反映されたかどうかを、現在は確認できない」と出す。

extension CtlSetting {
    /// この適用が書き換える設定の種類。
    public var kind: SettingsKind {
        switch self {
        case .endpoints, .mtu: return .endpoints
        case .listen: return .listen
        }
    }
}

/// 編集の初期値を、何から作ったか。
public enum DraftBasis: Equatable {
    case published   // 公開値 (動いているサービスが起動時に読んだ値)
    case saved       // 保存済みの値 (適用が成功し、まだ反映を確認できていない)
    case empty       // 元にできる値が無い (空から入力する)
}

/// 編集を始めるときの内容。
public struct EditStart: Equatable {
    public var kind: SettingsKind
    public var basis: DraftBasis
    public var rows: [EndpointRow]   // 接続先 (kind が endpoints のとき。1 件以上)
    public var port: String          // 待ち受けのポート (kind が listen のとき)
    /// 編集の対象のプロファイル (編集を始めた時点で、公開用の状態に出ていた名前。項目が無ければ nil)。
    /// 適用するときに、今の名前と同じであることを確かめる (違えば、別のプロファイルを上書きするので適用しない)。
    public var profile: String?

    public init(kind: SettingsKind, basis: DraftBasis, rows: [EndpointRow], port: String, profile: String? = nil) {
        self.kind = kind
        self.basis = basis
        self.rows = rows
        self.port = port
        self.profile = profile
    }
}

/// 編集の欄に添える、初期値の元の断り書き (公開値が元のときは空)。
public func draftBasisNote(_ basis: DraftBasis) -> String {
    switch basis {
    case .published:
        return ""
    case .saved:
        return "編集の元は、直前に適用して保存済みの値 (まだ反映されていない、または反映を確認できていない。上の表示 = 動いているサービスが起動時に読んだ値とは違う)。"
    case .empty:
        return "今の値を読めていないので、空から入力する。サービスが古い版だと、適用は失敗する (その場合は何も変わらない)。"
    }
}

/// 反映の観測に使える公開状態か: 新しい running だけ (古い・先の時刻・範囲外の間隔・読めない状態は health が unknown になる。
/// 停止の記録は、どれだけ前のものでも stopped のまま残るので、使わない)。
public func reflectionObservable(_ ev: Evaluation) -> Bool {
    ev.health == .connected || ev.health == .noLink
}

/// 保存済みの値の、今の扱い。
public enum PendingState: Equatable {
    case none                  // 反映待ちは無い (適用していない、または反映を確認して解消した)
    case notReflected          // 新しい公開状態に、保存済みの値と違う値が出ている = まだ反映されていない
    case unconfirmed(String)   // 反映されたかどうかを、現在は確認できない (理由)
}

/// 適用が成功して、まだ反映を確認できていない設定 (保存済みの値)。公開値 (Evaluation) とは別に持つ。
public struct PendingSettings: Equatable {
    /// 保存済みの値。反映を確認したら nil に戻り、次に適用が成功するまで nil のまま。
    public private(set) var saved: CtlSetting?
    /// 保存済みの値を書いたプロファイル (適用した編集の対象。プロファイルの項目が無い状態で適用したなら nil)。
    public private(set) var profile: String?

    public init() {}

    /// 適用が成功した (呼ぶのは、root 側が成功を返したときだけ)。前の反映待ちは、この値で置き換わる。
    /// profile は、適用した編集の対象のプロファイル (EditStart.profile)。
    public mutating func recordApplied(_ setting: CtlSetting, profile: String? = nil) {
        saved = setting
        self.profile = profile
    }

    /// このアプリからのプロファイルの切り替えが成功した。保存済みの値は、切り替える前のプロファイルのものなので捨てる
    /// (切り替えたあとのプロファイルの編集の元や、未反映の案内に使わない)。切り替え先が同じ名前でも捨てる:
    /// 名前の変更や追加を挟むと、同じ名前が別の内容を指しうるので、名前の一致を「同じプロファイル」の根拠にしない。
    public mutating func profileSwitched() {
        saved = nil
        profile = nil
    }

    private enum Compared { case same, different, unavailable }

    /// 保存済みの値と、公開値を比べる (公開状態が信頼できるかどうかは、ここでは見ない)。
    private func compare(_ setting: CtlSetting, _ ev: Evaluation) -> Compared {
        switch (setting, settingsInfo(ev).content) {
        case (.endpoints(let v), .endpoints(let list)):
            return list == v.items ? .same : .different
        case (.listen(let v), .listen(_, let port?)):
            return port == v.port ? .same : .different
        case (.mtu(let v), _):
            guard let cur = ev.status?.mtuValue else { return .unavailable }
            return cur == v.mtu ? .same : .different
        default:
            return .unavailable // 項目が無い・読めない・役割が違う
        }
    }

    /// 公開状態を 1 回観測する (読み直すたびに呼ぶ)。信頼できる新しい公開状態で一致を観測したら、反映待ちを解消して true。
    /// 新しい running が、保存済みの値とは別のプロファイルを示した場合も、捨てて true (値を比べる相手が、別のプロファイルの
    /// 公開値になったため。一致していても「反映」ではなく、違っていても「未反映」ではない)。
    /// 解消は一方向: ここで nil にした値を、そのあとの観測 (別の値・欠落) から作り直す経路は無い。
    @discardableResult
    public mutating func observe(_ ev: Evaluation) -> Bool {
        guard let setting = saved, reflectionObservable(ev) else { return false }
        if let bound = profile, let now = publishedProfile(ev), now != bound {
            saved = nil
            profile = nil
            return true
        }
        guard compare(setting, ev) == .same else { return false }
        saved = nil
        profile = nil
        return true
    }

    /// 保存済みの値の、今の扱い (observe のあとで見る)。
    public func state(_ ev: Evaluation) -> PendingState {
        guard let setting = saved else { return .none }
        guard reflectionObservable(ev) else {
            switch ev.health {
            case .stopped: return .unconfirmed("サービスが停止を記録している")
            default: return .unconfirmed("公開用の状態が新しくない、または読めない")
            }
        }
        switch compare(setting, ev) {
        case .same: return .none // 次の observe で解消する
        case .different: return .notReflected
        case .unavailable: return .unconfirmed("公開用の状態ファイルに、比べられる値が無い")
        }
    }

    /// 設定の欄に出す案内 (反映待ちが無ければ空)。「まだ反映されていない」と「現在は確認できない」を分けて出す。
    public func note(_ ev: Evaluation) -> String {
        guard let setting = saved else { return "" }
        let whose = profile.map { "プロファイル \($0) の" } ?? ""
        let what: String
        switch setting {
        case .endpoints(let v): what = "\(whose)接続先: \(v.items.joined(separator: "、"))"
        case .listen(let v): what = "\(whose)待ち受けポート: \(v.port)"
        case .mtu(let v): what = "\(whose)MTU: \(v.mtu)"
        }
        switch state(ev) {
        case .none:
            return ""
        case .notReflected:
            return "保存済みで、まだ反映されていない\(what)。再起動すると反映されます。"
        case .unconfirmed(let why):
            return "保存済みの\(what)。反映されたかどうかは、現在は確認できない (\(why))。"
        }
    }

    /// 編集を始めるときの内容。役割が分からなければ nil (編集できない)。
    /// 同じ種類で、同じプロファイルの保存済みの値があれば、それを元にする。無ければ公開値、それも無ければ空から。
    /// 保存済みの値のプロファイルが、今の公開状態のプロファイルと違えば、元にしない (別のプロファイルの値を、今の
    /// プロファイルの編集の初期値にしない)。返す内容の profile は、今の公開状態のプロファイル。
    public func editStart(_ ev: Evaluation) -> EditStart? {
        let info = settingsInfo(ev)
        guard let kind = info.editable else { return nil }
        let now = publishedProfile(ev)
        if let setting = saved, setting.kind == kind, profile == now {
            switch setting {
            case .endpoints(let v):
                return EditStart(kind: kind, basis: .saved, rows: v.items.map(splitEndpoint), port: "", profile: now)
            case .listen(let v):
                return EditStart(kind: kind, basis: .saved, rows: [], port: String(v.port), profile: now)
            case .mtu:
                break
            }
        }
        switch (kind, info.content) {
        case (.endpoints, .endpoints(let list)) where !list.isEmpty:
            return EditStart(kind: kind, basis: .published, rows: list.map(splitEndpoint), port: "", profile: now)
        case (.listen, .listen(_, let port?)):
            return EditStart(kind: kind, basis: .published, rows: [], port: String(port), profile: now)
        case (.endpoints, _):
            return EditStart(kind: kind, basis: .empty, rows: [EndpointRow(host: "", port: "")], port: "", profile: now)
        case (.listen, _):
            return EditStart(kind: kind, basis: .empty, rows: [], port: "", profile: now)
        }
    }
}
