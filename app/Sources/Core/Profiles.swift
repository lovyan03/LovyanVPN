import Foundation

// プロファイル (接続先ごとの設定の組) の表示と操作。画面 (Sources/App) から独立していて、Tests/ で確かめる。
//
//   - 表示: 公開用の状態ファイルの profile (動いているサービスが起動時に読んだプロファイルの名前) と
//     profiles (書いた時点で在るプロファイルの名前の一覧) を読む。管理者の確認は要らない。
//   - 操作: root 側の lovyanvpnctl switch / add-profile / remove-profile / rename-profile が行う (Ctl.swift)。
//     名前は、root 側 (internal/config の CheckProfileName) と同じ規則でここでも検査し、通ったものだけを渡す。
//     追加する内容 (JSON) は検査せずにそのまま渡し、検査は root 側に任せる (相手の公開鍵・事前共有鍵を含む完全な
//     JSON を、アプリの外で用意して貼り付ける。アプリは、項目ごとの入力欄を持たない)。
//   - 切り替え (switch) は、root 側が再起動まで行う。「反映済み」と出すのは、切り替えの完了より後に書かれた新しい
//     running の公開状態で、profile が切り替え先の名前になっているのを観測してから (PendingSwitch)。
//     古い状態・停止の記録・切り替えより前に書かれた状態では、名前が一致していても反映済みにしない。
//   - 追加・削除・名前の変更は再起動を伴わない。一覧は、次の公開状態の読み取りで更新される。

/// プロファイルの名前の長さの上限 (root 側と同じ)。
public let maxProfileNameLen = 32
/// プロファイルの件数の上限 (root 側の MaxProfiles と同じ。表示する件数の上限に使う)。
public let maxProfiles = 32
/// 追加する内容 (JSON) の大きさの上限 (root 側の maxProfileBytes と同じ)。
public let maxProfileBytes = 64 << 10

/// 名前の規則の説明。
public let profileNameRule = "英小文字・数字・ハイフンで 1〜\(maxProfileNameLen) 文字、先頭は英小文字か数字"

/// 検査を通ったプロファイルの名前。作れるのは validateProfileName だけ。
public struct ValidatedProfileName: Equatable {
    public let name: String

    fileprivate init(name: String) { self.name = name }
}

/// プロファイルの名前を検査する (root 側の CheckProfileName と同じ規則)。形の違う入力は、直さずに断る
/// (空白を削る・大文字を直す、などをしない)。
public func validateProfileName(_ s: String) -> Result<ValidatedProfileName, SettingsRejection> {
    let b = Array(s.utf8)
    var ok = (1...maxProfileNameLen).contains(b.count)
    for (i, c) in b.enumerated() where ok {
        let lower = c >= 0x61 && c <= 0x7a, digit = c >= 0x30 && c <= 0x39
        ok = lower || digit || (c == UInt8(ascii: "-") && i > 0)
    }
    if ok { return .success(ValidatedProfileName(name: s)) }
    let shown = s.count > 40 ? String(s.prefix(40)) + "…" : s
    return .failure(SettingsRejection(reasons: ["プロファイルの名前 \"\(shown)\" が規則に合わない (\(profileNameRule)。空白・大文字・全角の文字は使えない)"]))
}

/// プロファイルの操作のうち、名前だけで決まるもの (追加は、内容を標準入力で渡すので別: CtlRunner.addProfile)。
public enum ProfileOp: Equatable {
    case switchTo(ValidatedProfileName)
    case remove(ValidatedProfileName)
    case rename(from: ValidatedProfileName, to: ValidatedProfileName)

    /// lovyanvpnctl に渡す引数: 固定の語と、検査を通った名前。
    public var args: [String] {
        switch self {
        case .switchTo(let n): return ["switch", n.name]
        case .remove(let n): return ["remove-profile", n.name]
        case .rename(let a, let b): return ["rename-profile", a.name, b.name]
        }
    }

    public var title: String {
        switch self {
        case .switchTo: return "プロファイルの切り替え"
        case .remove: return "プロファイルの削除"
        case .rename: return "プロファイルの名前の変更"
        }
    }

    var prompt: String {
        switch self {
        case .switchTo(let n): return "LovyanVPN が有効なプロファイルを \(n.name) に切り替え、トンネルを起動し直します。"
        case .remove(let n): return "LovyanVPN がプロファイル \(n.name) を削除します (元に戻せません)。"
        case .rename(let a, let b): return "LovyanVPN がプロファイル \(a.name) の名前を \(b.name) に変えます。"
        }
    }
}

/// 貼り付けられた内容 (追加する JSON) を、渡す前に確かめる。よければ nil、だめなら理由。
/// 見るのは、空でないことと大きさだけ (中身の検査は root 側。管理者の確認を出すまでもない入力だけを、ここで断る)。
public func profileJSONProblem(_ json: String) -> String? {
    if json.unicodeScalars.allSatisfy({ CharacterSet.whitespacesAndNewlines.contains($0) }) { return "追加する内容 (JSON) が空" }
    if json.utf8.count > maxProfileBytes { return "追加する内容が大きすぎる (\(json.utf8.count) バイト。上限 \(maxProfileBytes) バイト)" }
    return nil
}

/// 貼り付けられた内容の要約 (画面に出す)。値は出さない (事前共有鍵を含むため)。出すのは大きさと、項目の名前だけ。
public func profileJSONSummary(_ json: String) -> String {
    let size = "\(json.utf8.count) バイト"
    guard let obj = try? JSONSerialization.jsonObject(with: Data(json.utf8)), let dict = obj as? [String: Any] else {
        return "\(size)。JSON のオブジェクトとして読めない (このまま渡すと、root 側の検査が断る)"
    }
    let keys = dict.keys.sorted().map { $0.count > 40 ? String($0.prefix(40)) + "…" : $0 }
    let shown = keys.prefix(16).joined(separator: ", ") + (keys.count > 16 ? " ほか \(keys.count - 16) 個" : "")
    return "\(size)。項目: \(shown.isEmpty ? "(無い)" : shown) (値は表示しない)"
}

// ---------------------------------------------------------------- 一覧の表示

/// 公開用の状態ファイルから読んだプロファイルの情報。
public struct ProfilesInfo: Equatable {
    /// 在るプロファイルの名前 (名前の規則に合うものだけ。maxProfiles 件まで)。
    public var names: [String]
    /// 動いているサービスが起動時に読んだプロファイルの名前 (読めなければ nil)。
    public var running: String?
    /// 一覧を表示できない理由・補足 (無ければ空)。
    public var note: String
}

/// 公開用の状態ファイルに出ているプロファイルの名前 (動いているサービスが起動時に読んだもの)。
/// 項目が無い・型が違う・名前の規則に合わない・状態ファイルを読めていない場合は nil。
/// 公開値 (endpoints / listen) は、このプロファイルの値。設定の編集値・保存済みの値は、この名前に結び付ける (Pending.swift)。
public func publishedProfile(_ ev: Evaluation) -> String? {
    guard case .value(let p)? = ev.status?.profile, case .success = validateProfileName(p) else { return nil }
    return p
}

/// 読んだ結果から、プロファイルの欄に出す内容を作る。
public func profilesInfo(_ ev: Evaluation) -> ProfilesInfo {
    guard let st = ev.status else {
        return ProfilesInfo(names: [], running: nil, note: "公開用の状態ファイルを読めていないので、プロファイルの一覧を表示できない (追加はできる)")
    }
    let running = publishedProfile(ev)
    var notes: [String] = []
    var names: [String] = []
    switch st.profiles {
    case .value(let list)?:
        let valid = list.filter { if case .success = validateProfileName($0) { return true } else { return false } }
        var seen = Set<String>()
        let unique = valid.filter { seen.insert($0).inserted }
        names = Array(unique.prefix(maxProfiles))
        if unique.count != list.count || names.count != unique.count {
            notes.append("一覧のうち \(list.count - names.count) 件は表示しない (名前が規則に合わない・重複している・上限の \(maxProfiles) 件を超えている)")
        }
        if names.isEmpty && list.isEmpty { notes.append("プロファイルの一覧 (profiles) が空") }
    case .invalid?:
        notes.append("プロファイルの一覧 (profiles) を読めない: 文字列の一覧でない (サービスとアプリの版が合っていない可能性)")
    case nil:
        notes.append("プロファイルの一覧 (profiles) が公開用の状態ファイルに無い (サービスが古い可能性: プロファイルを公開するのは stage1-15 以降)")
    }
    if !names.isEmpty {
        if let r = running {
            if !names.contains(r) {
                notes.append("動いているサービスのプロファイル \(r) が一覧に無い (有効なプロファイルの名前を変えた直後は、再起動するまで古い名前のまま)。有効なものを判定できないので、削除は出さない")
            }
        } else {
            notes.append("動いているサービスのプロファイルの名前 (profile) を読めない。有効なものを判定できないので、削除は出さない")
        }
    }
    return ProfilesInfo(names: names, running: running, note: notes.joined(separator: "\n"))
}

/// 一覧の 1 行。
public struct ProfileRow: Equatable {
    public var name: String
    /// 名前の横に出す印 (無ければ空)。
    public var mark: String
    public var canSwitch: Bool
    public var canRemove: Bool
    /// 削除できない理由 (削除できるなら空)。
    public var removeNote: String
}

/// 一覧の行を作る。pendingTarget は、このアプリから切り替えて、まだ反映を確認できていない切り替え先。
///   - 印: 動いているサービスのプロファイルに「有効」。公開状態が新しい running でなければ「最後に読めた時点で有効」。
///   - 切り替え: 新しい running が使っているもの (切り替え待ちが無いとき) と、切り替え待ちの先には出さない。
///     公開状態が新しくない間は、どれにも出す (既に有効なものへの切り替えは、root 側が何も変えずに成功を返す)。
///   - 削除: 有効なもの (動いているサービスのプロファイル) と、切り替え待ちの先には出さない。root 側も、有効なものの
///     削除を断る。有効なものを判定できない間 (名前が一覧に無い・読めない) は、どれにも出さない。
public func profileRows(_ info: ProfilesInfo, _ ev: Evaluation, pendingTarget: String?) -> [ProfileRow] {
    let fresh = reflectionObservable(ev)
    let activeKnown = info.running.map { info.names.contains($0) } ?? false
    return info.names.map { name in
        let isRunning = name == info.running, isTarget = name == pendingTarget
        var marks: [String] = []
        if isRunning { marks.append(fresh ? "有効" : "最後に読めた時点で有効") }
        if isTarget && !isRunning { marks.append("切り替え先 (反映の確認待ち)") }
        let canSwitch = !isTarget && !(fresh && isRunning && pendingTarget == nil)
        var removeNote = ""
        if !activeKnown {
            removeNote = "有効なプロファイルを判定できないので、削除できない"
        } else if isRunning {
            removeNote = "有効なプロファイルは削除できない (先に、別のプロファイルへ切り替える)"
        } else if isTarget {
            removeNote = "切り替え先に指定してあるので、削除できない"
        }
        return ProfileRow(name: name, mark: marks.joined(separator: "・"), canSwitch: canSwitch, canRemove: removeNote.isEmpty, removeNote: removeNote)
    }
}

// ---------------------------------------------------------------- 切り替えの反映待ち

/// このアプリからの切り替えが成功して、まだ反映を確認できていない切り替え先。
/// 設定の反映待ち (PendingSettings) と同じ考え方: 解消は、信頼できる公開状態で一致を観測したときだけで、一方向。
public struct PendingSwitch: Equatable {
    /// 切り替え先。反映を確認したら nil に戻り、次に切り替えが成功するまで nil のまま。
    public private(set) var target: String?
    /// 切り替え (root 側の実行) が完了した時刻。これより後に書かれた公開状態だけを、反映の観測に使う
    /// (切り替えの前から在った内容や、起動し直しで終わった前のプロセスが書いた内容を、反映と読まない)。
    public private(set) var since: Date?
    /// 最後に反映を確認した名前 (「反映済み」の表示用)。
    public private(set) var confirmed: String?

    public init() {}

    /// 切り替えが成功した (呼ぶのは、root 側が成功を返したときだけ)。at は、root 側の実行が終わった時刻。
    public mutating func recordSwitched(_ name: ValidatedProfileName, at: Date) {
        target = name.name
        since = at
        confirmed = nil
    }

    /// 名前の変更が成功した。切り替え待ちの先の名前だったら、新しい名前で待つ。
    public mutating func renamed(from: ValidatedProfileName, to: ValidatedProfileName) {
        if target == from.name { target = to.name }
        if confirmed == from.name { confirmed = nil }
    }

    /// 次の操作を始めるときに、前の「反映済み」の表示を消す。
    public mutating func clearConfirmed() {
        confirmed = nil
    }

    private enum Compared { case same, old, different, unavailable }

    private func compare(_ ev: Evaluation) -> Compared {
        guard let target = target, let since = since, case .value(let p)? = ev.status?.profile else { return .unavailable }
        if p != target { return .different }
        guard let at = ev.updatedAt, at > since else { return .old }
        return .same
    }

    /// 公開状態を 1 回観測する (読み直すたびに呼ぶ)。切り替えの完了より後に書かれた新しい running で、profile が
    /// 切り替え先と一致していたら、切り替え待ちを解消して true。
    @discardableResult
    public mutating func observe(_ ev: Evaluation) -> Bool {
        if let c = confirmed, reflectionObservable(ev), case .value(let p)? = ev.status?.profile, p != c {
            confirmed = nil // そのあとで別のプロファイルに変わった。「反映済み」を出し続けない
        }
        guard let t = target, reflectionObservable(ev), compare(ev) == .same else { return false }
        target = nil
        since = nil
        confirmed = t
        return true
    }

    /// 切り替え待ちの、今の扱い (observe のあとで見る)。
    public func state(_ ev: Evaluation) -> PendingState {
        guard target != nil else { return .none }
        guard reflectionObservable(ev) else {
            switch ev.health {
            case .stopped: return .unconfirmed("サービスが停止を記録している。開始すると、このプロファイルで始まる")
            default: return .unconfirmed("公開用の状態が新しくない、または読めない")
            }
        }
        switch compare(ev) {
        case .same: return .none // 次の observe で解消する
        case .old: return .unconfirmed("公開用の状態が、切り替えの完了より前に書かれたもの。数秒で更新される")
        case .different: return .notReflected
        case .unavailable: return .unconfirmed("公開用の状態ファイルに、プロファイルの名前が無い")
        }
    }

    /// プロファイルの欄に出す案内 (切り替え待ちも、反映済みの表示も無ければ空)。
    public func note(_ ev: Evaluation) -> String {
        guard let t = target else {
            return confirmed.map { "反映済み: プロファイル \($0) で動いていることを確認した。" } ?? ""
        }
        switch state(ev) {
        case .none:
            return ""
        case .notReflected:
            var now = "別のプロファイル"
            if case .value(let p)? = ev.status?.profile { now = p }
            return "プロファイル \(t) へ切り替えたが、動いているサービスは、まだ \(now)。起動し直しの途中なら数秒で変わる (変わらなければ、上の「再起動」)。"
        case .unconfirmed(let why):
            return "プロファイル \(t) へ切り替えた。反映されたかどうかは、現在は確認できない (\(why))。"
        }
    }

    /// 反映済みの表示か (色分け用)。
    public var isConfirmedNote: Bool { target == nil && confirmed != nil }
}
