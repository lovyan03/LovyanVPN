import Foundation

// AirPlay 連動: トンネルの開始・停止に合わせて、macOS の AirPlay の設定 forceAirPlay2NTP (com.apple.airplay) を
// オンにする・削除する。画面 (Sources/App) から独立していて、Tests/ で確かめる。
//
//   - 設定は 2 か所 (/Library/Preferences と /var/root/Library/Preferences の com.apple.airplay) に書く。
//     反映には、cfprefsd・AirPlayXPCHelper・audiomxd の再起動が要る。どちらも root が要るので、lovyanvpnctl の実行と同じ
//     管理者の確認の中で行う (Ctl.swift)。
//   - 実行するコマンドは固定の文字列 (airPlayShell)。利用者の入力は入らない。defaults と killall は絶対パスで呼ぶ。
//   - 今の設定値は、/Library/Preferences/com.apple.airplay.plist を管理者の確認なしで読んで判定する。
//     読めない・形が違う場合は「確認できない」(オフとは読まない)。
//   - トンネルの状態と設定のずれ (再起動後の自動起動や、CLI での操作で生じる) は、表示するだけ。合わせ直すのは、
//     利用者が「同期する」を押したときだけ (状態の読み取りの結果から、自動では実行しない)。
//   - 同期の向きを決めるのは、「今の状態」と言える公開状態だけ (airPlayLink)。停止の記録は、どれだけ前のものでも残り、
//     そのあとの開始を公開側へ書けていない場合も残るので、古い停止の記録と、このアプリからの開始より前に書かれた
//     停止の記録では、向きを決めない (「現在は確認できない」)。操作の直後の待ち (15 秒) が過ぎたことは、状態を確認できた
//     ことの代わりにならない。

/// 設定の項目名。
public let airPlayKey = "forceAirPlay2NTP"

/// 今の設定値を読むファイル (管理者の確認なしで読める側)。
public let defaultAirPlayPlistPath = "/Library/Preferences/com.apple.airplay.plist"

/// 設定の反映のために再起動するヘルパー (この順に killall する)。
public let airPlayHelpers = ["cfprefsd", "AirPlayXPCHelper", "audiomxd"]

/// 設定の書き換えに使う道具と、書く場所。製品が使うのは system だけ (試験は、代役を渡す)。
public struct AirPlayTools: Equatable {
    public var defaults: String
    public var killall: String
    public var domains: [String]
    /// 設定のファイルの形式を確かめる道具 (読むだけで、ファイルは書き換えない: 変換の結果は標準出力へ出させる。
    /// 削除の前後に、項目が「無い」と言ってよいかを確かめるのに使う)。
    public var plutil: String

    public init(defaults: String, killall: String, domains: [String], plutil: String = "/usr/bin/plutil") {
        self.defaults = defaults
        self.killall = killall
        self.domains = domains
        self.plutil = plutil
    }

    public static let system = AirPlayTools(defaults: "/usr/bin/defaults", killall: "/usr/bin/killall",
                                            domains: ["/Library/Preferences/com.apple.airplay", "/var/root/Library/Preferences/com.apple.airplay"])
}

/// コマンドの出力の最後の行に付ける、設定の結果の目印。
public let airPlayMarker = "@@lovyanvpn-airplay="

/// 設定の結果。
public enum AirPlayOutcome: Equatable {
    case on               // オンにして、読み直して確かめた
    case off              // 削除して、読み直して確かめた
    case failed(String)   // 失敗した段階: write / read / delete / restart / verify
    case missing          // 結果の目印が無い (どうなったか分からない)

    /// 失敗の内容 (成功なら空)。
    public var problem: String {
        switch self {
        case .on, .off: return ""
        case .failed("write"): return "設定を書けなかった"
        case .failed("read"): return "設定を読めなかった (項目が在るか無いかを確認できないので、削除できたとは言えない)"
        case .failed("delete"): return "設定を削除できなかった"
        case .failed("restart"): return "設定は書き換えたが、ヘルパー (\(airPlayHelpers.joined(separator: "・"))) を再起動できなかった"
        case .failed("verify"): return "書き換えたあとに読み直すと、期待した値になっていなかった"
        case .failed(let step): return "失敗した (段階: \(step))"
        case .missing: return "結果を確認できなかった (設定のコマンドの結果が出力に無い)"
        }
    }
}

/// 設定を合わせるシェルのコマンド (固定の文字列。道具が system なら、毎回同じ文字列になる)。
///   on:  2 か所へ forceAirPlay2NTP = 1 を書く → ヘルパーを再起動する → 2 か所を読み直して 1 であることを確かめる
///   off: 2 か所から項目を削除する (無いと確認できたら何もしない) → ヘルパーを再起動する → 2 か所に項目が無いことを確かめる
/// 最後の行に結果の目印を出す。途中で失敗したら、その段階を目印に出して、そこで止める (終了コードは 0:
/// 先に実行した lovyanvpnctl は成功しているので、全体を失敗にはせず、目印で「設定は失敗した」と伝える)。
/// 動いていないヘルパー (killall の「No matching processes」) は、再起動するものが無いだけなので、失敗にしない。
///
/// off の「項目が無い」は、無いことを確認できたときだけ (apk)。「defaults read が失敗した」ことを「無い」の根拠にしない:
/// 読めない (I/O の失敗・壊れたファイルなど) 場合も read は失敗するので、それを「無い」と読むと、削除も確認もできて
/// いないのに成功の目印を出してしまう。確認の方法は、その場所の全体を書き出させ (defaults export。項目が無い・場所が
/// 無い場合も、成功して空の内容を返す)、成功して、内容が plist の形で、その中に項目名が無いこと。設定のファイルが在るのに
/// 形式が正しくない場合 (defaults は、これを空の場所として返す) も、先に形式を確かめて「読めない」にする
/// (plutil で XML に直させ、最上位が辞書であること。plutil -lint は、裸の文字列も plist として通すので使わない)。
/// 読めない場合は、理由 (道具の出力) を出して、段階 read の失敗で止める (成功の目印は出さない)。
public func airPlayShell(_ t: AirPlayTools, on: Bool) -> String {
    let d = shellQuote(t.defaults), k = shellQuote(t.killall), key = shellQuote(airPlayKey)
    var s = ["apf() { echo \"\(airPlayMarker)failed:$1\"; exit 0; }"]
    if !on {
        // apk 場所: 項目が無いと確認できたら 0、在れば 1。確認できなければ、理由を出して段階 read の失敗で終わる
        s.append("apk() { if [ -e \"$1.plist\" ]; then o=$(\(shellQuote(t.plutil)) -convert xml1 -o - \"$1.plist\" 2>&1) || { echo \"$o\"; apf read; }; "
                 + "case \"$o\" in *'<plist version=\"1.0\">'?'<dict'*) ;; *) echo \"$1.plist: not a dictionary plist\"; apf read ;; esac; fi; "
                 + "o=$(\(d) export \"$1\" - 2>&1) || { echo \"$o\"; apf read; }; "
                 + "case \"$o\" in *'<plist'*'</plist>'*) ;; *) echo \"$o\"; apf read ;; esac; "
                 + "case \"$o\" in *\(shellQuote("<key>\(airPlayKey)</key>"))*) return 1 ;; esac; return 0; }")
    }
    for dom in t.domains.map(shellQuote) {
        if on {
            s.append("\(d) write \(dom) \(key) -int 1 2>&1 || apf write")
        } else {
            s.append("apk \(dom) || { \(d) delete \(dom) \(key) 2>&1 || apf delete; }")
        }
    }
    for h in airPlayHelpers.map(shellQuote) {
        s.append("o=$(\(k) \(h) 2>&1) || case \"$o\" in *'No matching processes'*) ;; *) echo \"$o\"; apf restart ;; esac")
    }
    for dom in t.domains.map(shellQuote) {
        if on {
            s.append("[ \"$(\(d) read \(dom) \(key) 2>/dev/null)\" = 1 ] || apf verify")
        } else {
            s.append("apk \(dom) || apf verify")
        }
    }
    s.append("echo \"\(airPlayMarker)\(on ? "on" : "off")\"")
    return s.joined(separator: "; ")
}

/// コマンドの出力から、最後の行の目印を取り出す。text は、目印の行を除いた残り。
/// 目印として読むのは最後の行だけ (先に実行した lovyanvpnctl の出力に同じ形の行があっても、結果とは読まない)。
public func splitAirPlayMarker(_ output: String) -> (text: String, outcome: AirPlayOutcome) {
    var lines = output.split(separator: "\n", omittingEmptySubsequences: false).map(String.init)
    while let last = lines.last, last.trimmingCharacters(in: .whitespaces).isEmpty { lines.removeLast() }
    guard let last = lines.last, last.hasPrefix(airPlayMarker) else {
        return (output, .missing)
    }
    lines.removeLast()
    let text = lines.joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines)
    let value = String(last.dropFirst(airPlayMarker.count))
    switch value {
    case "on": return (text, .on)
    case "off": return (text, .off)
    default:
        if value.hasPrefix("failed:"), value.count > "failed:".count { return (text, .failed(String(value.dropFirst("failed:".count)))) }
        return (text, .missing)
    }
}

// ---------------------------------------------------------------- 今の設定値の読み取り

/// 今の設定値 (管理者の確認なしで読める側のファイルから)。
public enum AirPlaySetting: Equatable {
    case on
    case off               // 項目が無い・ファイルが無い・値が偽
    case unknown(String)   // 確認できない (理由)
}

/// ファイルを読んだ結果から、設定値を判定する。
/// オンと読むのは、真の値 (論理値の真・0 でない整数・"1" / "true" / "yes" の文字列) だけ。読めない・形が違う場合は
/// 「確認できない」で、オフとは読まない。ファイルや項目が無いのは、設定されていない = オフ。
public func airPlaySetting(_ source: StatusSource) -> AirPlaySetting {
    let data: Data
    switch source {
    case .missing: return .off
    case .unreadable(let why): return .unknown("設定のファイルを読めない: \(why)")
    case .data(let d): data = d
    }
    guard let obj = try? PropertyListSerialization.propertyList(from: data, options: [], format: nil) else {
        return .unknown("設定のファイルの形式を読めない")
    }
    guard let dict = obj as? [String: Any] else { return .unknown("設定のファイルの形が想定と違う") }
    guard let v = dict[airPlayKey] else { return .off }
    if let n = v as? NSNumber { return n.doubleValue != 0 ? .on : .off } // 論理値と数値
    if let str = v as? String {
        switch str.lowercased() {
        case "1", "true", "yes": return .on
        case "0", "false", "no": return .off
        default: break
        }
    }
    return .unknown("\(airPlayKey) の値を読めない (論理値でも数値でもない)")
}

/// path の設定値を読む (ファイルの読み方は、公開用の状態ファイルと同じ: 通常ファイルだけ、大きすぎるものは読まない)。
public func readAirPlaySetting(path: String) -> AirPlaySetting {
    airPlaySetting(readStatusSource(path: path))
}

/// AirPlay 連動の欄に出す内容。
public struct AirPlayLink: Equatable {
    public var text: String
    /// トンネルの状態と設定が食い違っている。
    public var mismatch: Bool
    /// 「同期する」で合わせる向き (true = オンにする / false = 削除する)。合わせるものが無い・判定できないなら nil。
    public var syncTo: Bool?
}

/// このアプリから行った、トンネルの操作の履歴 (成功したものだけ。アプリを開き直すと消える)。
/// 公開状態が「その操作より前に書かれたもの」かどうかの判定に使う。
public struct TunnelOps: Equatable {
    /// 最後に、開始か再起動が成功した時刻 (そのあと、トンネルは動いているはず)。
    public var lastUp: Date?
    /// 最後に、停止が成功した時刻 (そのあと、トンネルは止まっているはず)。
    public var lastStop: Date?

    public init() {}

    /// 操作が成功した (呼ぶのは、lovyanvpnctl が成功を返したときだけ)。at は、実行が終わった時刻。
    public mutating func record(_ action: CtlAction, at: Date) {
        switch action {
        case .start, .restart: lastUp = at
        case .stop: lastStop = at
        }
    }
}

/// 操作の直後に、公開状態の更新を待つ長さ (秒)。この間は「更新を待っている」と出す。過ぎたあとは「現在は確認できない」
/// と出す (待ちが過ぎたことを、状態を確認できたことの代わりにしない)。
public let airPlaySettleSeconds: TimeInterval = 15

/// トンネルの状態と設定値から、欄の内容を作る。
/// 動いている = 新しい running (接続中・未接続)。停止 = 停止を記録している。状態を確認できない間は、ずれを判定しない
/// (公開用の状態が古いだけでトンネルは動いている、という場合に、設定を消す向きの同期を勧めないため)。
///
/// 同期の向きを出すのは、公開状態を「今の状態」と言える場合だけ。now は判定する時刻、ops はこのアプリからの操作の履歴。
///   - このアプリからの開始・再起動より前に書かれた停止の記録、停止より前に書かれた running は、今の状態ではない。
///     操作から settle 秒の間は「更新を待っている」、過ぎても変わらなければ「現在は確認できない」(向きは出さない)。
///   - 停止の記録は、新しい (running と同じ基準: 書く間隔の 3 回分 + 5 秒以内) ものだけを「今も止まっている」と読む。
///     古い停止の記録は、そのあとの開始を公開側へ書けていない場合も残るので、設定がオンでも、削除する向きを出さない。
///     (停止の記録で設定も無い場合は、合わせるものが無いので、古くても従来どおりの表示。)
public func airPlayLink(_ ev: Evaluation, setting: AirPlaySetting, now: Date, ops: TunnelOps = TunnelOps(),
                        settle: TimeInterval = airPlaySettleSeconds) -> AirPlayLink {
    let running: Bool?
    switch ev.health {
    case .connected, .noLink: running = true
    case .stopped: running = false
    case .unknown: running = nil
    }
    let settingText: String
    switch setting {
    case .unknown(let why):
        return AirPlayLink(text: "設定を確認できない (\(why))", mismatch: false, syncTo: nil)
    case .on: settingText = "設定はオン"
    case .off: settingText = "設定はオフ"
    }
    // このアプリからの操作より前に書かれた公開状態は、今の状態ではない (開始のあとの「停止の記録」、停止のあとの running)
    if let isRunning = running, let op = isRunning ? ops.lastStop : ops.lastUp, !(ev.updatedAt.map { $0 > op } ?? false) {
        if now.timeIntervalSince(op) < settle {
            return AirPlayLink(text: "操作の直後で、トンネルの状態の更新を待っている (数秒。合っているかは、そのあとで判定する)", mismatch: false, syncTo: nil)
        }
        let what = isRunning ? "停止より前に書かれた「動いている」記録" : "開始・再起動より前に書かれた停止の記録"
        return AirPlayLink(text: "\(settingText)。トンネルの今の状態を、現在は確認できない (公開用の状態が、このアプリからの\(what)のまま更新されていない)。合っているかは判定しない", mismatch: false, syncTo: nil)
    }
    switch (setting, running) {
    case (.unknown, _):
        return AirPlayLink(text: "設定を確認できない", mismatch: false, syncTo: nil) // 上で返している
    case (.on, true?):
        return AirPlayLink(text: "オン (トンネルが動いていて、設定もオン)", mismatch: false, syncTo: nil)
    case (.off, false?):
        return AirPlayLink(text: "オフ (トンネルは停止を記録していて、設定も無い)", mismatch: false, syncTo: nil)
    case (.off, true?):
        return AirPlayLink(text: "不一致: トンネルは動いているのに、設定がオフ (この Mac から VPN 越しの AirPlay は使えない)", mismatch: true, syncTo: true)
    case (.on, false?):
        // 設定を消す向きを出すのは、停止の記録が新しいときだけ
        var fresh = false
        if let at = ev.updatedAt, let limit = freshLimit(intervalSec: ev.status?.intervalSec) {
            let age = now.timeIntervalSince(at)
            fresh = age >= -futureSlack && age <= limit
        }
        guard fresh else {
            let ago = ev.updatedAt.map { "\(formatDuration(now.timeIntervalSince($0))) 前の" } ?? ""
            return AirPlayLink(text: "設定はオン。トンネルは\(ago)停止の記録のままで、今も止まっているかを、現在は確認できない (そのあとの開始を公開側へ書けていない場合も、この記録が残る)。合っているかは判定しない。止まっていて設定を消したい場合は「停止」を押す (停止は、設定の削除まで行う)", mismatch: false, syncTo: nil)
        }
        return AirPlayLink(text: "不一致: トンネルは停止を記録しているのに、設定がオン", mismatch: true, syncTo: false)
    case (.on, nil):
        return AirPlayLink(text: "設定はオン (トンネルの状態を確認できないので、合っているかは判定しない)", mismatch: false, syncTo: nil)
    case (.off, nil):
        return AirPlayLink(text: "設定はオフ (トンネルの状態を確認できないので、合っているかは判定しない)", mismatch: false, syncTo: nil)
    }
}
