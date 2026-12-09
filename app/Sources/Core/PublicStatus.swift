import Foundation

// 公開用の状態ファイル (/usr/local/lovyanvpn/pub/status.json、schema 1) の読み取りと解釈。
// 画面 (Sources/App) から独立していて、Tests/ の固定データで確かめる。
//
// 解釈の前提 (packaging/README.md「公開用の状態ファイル」の「鮮度の目安」と同じ):
//   - このファイルは「最後に公開側へ書けた内容」。分かるのは、書いた時点 (updated_at) の状態だけ。
//   - 新しい running は「最後の観測の時点では動いていた」。そのあとの停止を否定しない。
//   - 古い・先の時刻・ファイルが無い・読めない (壊れた JSON・知らない schema・知らない state) は、どれも
//     「状態を確認できない」。「止まっている」ではない (公開側だけ書けなくてもトンネルは動き続ける)。
//   - ここでの結果を理由に、開始・停止・再起動を自動で実行してはならない (操作は利用者がボタンで行うものだけ)。

/// このアプリが読める公開用の形式の版。
public let supportedSchema = 1

/// 公開用の状態ファイルの既定の場所。
public let defaultStatusPath = "/usr/local/lovyanvpn/pub/status.json"

/// 公開用の状態ファイルの内容 (schema 1)。知らない項目は読み飛ばす。
/// 判定に要る schema・state・updated_at だけを必須にし、表示用の項目は、無くても読めるようにしてある。
public struct PublicStatus: Decodable, Equatable {
    public struct DataPlane: Decodable, Equatable {
        public var state: String?
        public var writeState: String?
        public var readErrorCount: UInt64?
        public var writeErrorCount: UInt64?
        public var reattachCount: UInt64?
        public var reattachFailCount: UInt64?

        enum CodingKeys: String, CodingKey {
            case state
            case writeState = "write_state"
            case readErrorCount = "read_error_count"
            case writeErrorCount = "write_error_count"
            case reattachCount = "reattach_count"
            case reattachFailCount = "reattach_fail_count"
        }
    }

    public var schema: Int
    public var state: String
    public var updatedAt: String
    public var intervalSec: Double?
    public var version: String?
    public var src: String?
    public var pid: Int?
    public var role: String?
    public var established: Bool?
    public var peer: String?
    public var sessionAgeSec: Int64?
    public var handshakesOK: UInt64?
    public var wakeCount: UInt64?
    public var dataplane: DataPlane?
    /// 設定の値 (stage1-14 以降。initiator は endpoints、responder は listen だけが入る)。表示用で、状態の判定には使わない。
    /// 型が違っていても、ほかの項目の読み取りは失敗させない (Settings.swift の Lenient)。
    public var endpoints: Lenient<[String]>?
    public var listen: Lenient<String>?
    /// MTU の設定値と現在適用中の実効 MTU (stage1-22 以降)。表示・設定編集用。
    public var mtu: Lenient<Int>?
    public var effectiveMTU: Lenient<Int>?

    public var mtuValue: Int? {
        if case .value(let v)? = mtu, v > 0 { return v }
        return nil
    }
    public var effectiveMTUValue: Int? {
        if case .value(let v)? = effectiveMTU, v > 0 { return v }
        return nil
    }
    /// プロファイル (stage1-15 以降)。profile = 動いているサービスが起動時に読んだプロファイルの名前、
    /// profiles = 書いた時点で在るプロファイルの名前の一覧。表示用で、状態の判定には使わない (Profiles.swift)。
    public var profile: Lenient<String>?
    public var profiles: Lenient<[String]>?

    enum CodingKeys: String, CodingKey {
        case schema, state, version, src, pid, role, established, peer, dataplane, endpoints, listen, mtu, profile, profiles
        case effectiveMTU = "effective_mtu"
        case updatedAt = "updated_at"
        case intervalSec = "interval_sec"
        case sessionAgeSec = "session_age_sec"
        case handshakesOK = "handshakes_ok"
        case wakeCount = "wake_count"
    }
}

/// ファイルを読んだ結果 (解釈の入力)。試験では、実ファイルの代わりにこれを直接作る。
public enum StatusSource: Equatable {
    case missing               // ファイルが無い
    case unreadable(String)    // 在るが読めない (理由)
    case data(Data)
}

/// 読み込む大きさの上限 (実物は 1KB 未満)。
let statusMaxBytes = 1 << 20

/// path を読む。symlink の先も読む (置き場所は root だけが書ける)。通常ファイルでないもの・大きすぎるものは読まない。
public func readStatusSource(path: String) -> StatusSource {
    var st = stat()
    if stat(path, &st) != 0 {
        if errno == ENOENT || errno == ENOTDIR { return .missing }
        return .unreadable(String(cString: strerror(errno)))
    }
    if (st.st_mode & S_IFMT) != S_IFREG { return .unreadable("通常ファイルでない") }
    if st.st_size > off_t(statusMaxBytes) { return .unreadable("大きすぎる (\(st.st_size) バイト)") }
    guard let fh = FileHandle(forReadingAtPath: path) else {
        // stat のあとで消えた (置き換えの最中ではない: 置き換えは rename なので、名前は常に在る)
        return FileManager.default.fileExists(atPath: path) ? .unreadable("開けない (権限)") : .missing
    }
    defer { try? fh.close() }
    return .data(fh.readData(ofLength: statusMaxBytes))
}

/// メニューバーに出す 4 つの区分。
public enum Health: String, Equatable {
    case connected   // 接続中: 新しい running で、鍵世代があり、データ面が ok
    case noLink      // 動いているが接続中ではない: 新しい running だが、鍵世代が無いか、データ面が ok でない
    case stopped     // 停止を記録している: state が stopped / cleanup_failed (その時点で止まった)
    case unknown     // 状態を確認できない
}

/// 確認できない理由。
public enum UnknownReason: Equatable {
    case missing
    case unreadable(String)
    case badJSON
    case schema(Int)
    case badTime(String)
    case future(TimeInterval)   // 今より何秒先か
    case stale(TimeInterval)    // 何秒前か
    case badInterval(Double)    // 書く間隔 (interval_sec) が、書き手の出しうる範囲に無い
    case state(String)          // 知らない state
}

/// 解釈の結果。
public struct Evaluation: Equatable {
    public var health: Health
    public var reason: UnknownReason?      // health が unknown のときだけ
    /// 読めた内容。unknown でも、古い・先の時刻の場合は「最後に読めた内容」として持つ (参考の表示用。今の状態ではない)。
    public var status: PublicStatus?
    public var updatedAt: Date?
    public var age: TimeInterval?          // now - updatedAt
    public var headline: String            // 1 行の見出し
    public var detail: String              // 補足 (無ければ空)
}

/// 書く間隔 (interval_sec) として受け取る上限 (秒)。書き手 (Go) は time.Duration の秒数を書くので、
/// その最大 (2^63 - 1 ナノ秒 ≒ 9.22e9 秒) を超える値は、書き手が出しえない。
public let maxIntervalSec: Double = 9_223_372_036.854775807

/// 新しいと見なす範囲: 書く間隔の 3 回分 + 5 秒 (lovyanvpn status と同じ基準)。
/// 間隔が無い・0 以下なら既定の 5 秒で数える。有限でない・上限を超える間隔は、範囲を決められないので nil
/// (大きすぎる間隔をそのまま掛けると範囲が無限になり、どれだけ古い内容も「新しい」と読んでしまう)。
public func freshLimit(intervalSec: Double?) -> TimeInterval? {
    var iv = intervalSec ?? 5
    guard iv.isFinite, iv <= maxIntervalSec else { return nil }
    if iv <= 0 { iv = 5 }
    let limit = 3 * iv + 5
    return limit.isFinite ? limit : nil
}

/// 今より先の時刻を許す幅 (秒)。
public let futureSlack: TimeInterval = 5

/// RFC 3339 の時刻 (Go の RFC3339 / RFC3339Nano が書く形) を読む。文字列の全体がこの形であることを求める:
///   YYYY-MM-DDTHH:MM:SS[.小数 1〜9 桁](Z|±HH:MM)
/// 暦に無い日付 (2 月 30 日)・範囲外の時刻 (24 時・60 秒)・前後の余分な文字は、補正せずに読めないものとして返す
/// (標準の書式の読み取りは、これらを補正・無視して受け取るので使わない)。T と Z は大文字だけ (書き手が書く形)。
public func parseRFC3339(_ s: String) -> Date? {
    let b = Array(s.utf8)
    var i = 0
    /// ちょうど n 桁の ASCII の数字を読む。
    func num(_ n: Int) -> Int? {
        guard i + n <= b.count else { return nil }
        var v = 0
        for k in i..<(i + n) {
            guard b[k] >= 0x30, b[k] <= 0x39 else { return nil }
            v = v * 10 + Int(b[k] - 0x30)
        }
        i += n
        return v
    }
    /// 決まった 1 文字を読む。
    func lit(_ c: Character) -> Bool {
        guard i < b.count, b[i] == c.asciiValue else { return false }
        i += 1
        return true
    }
    guard let year = num(4), lit("-"), let month = num(2), lit("-"), let day = num(2), lit("T"),
          let hour = num(2), lit(":"), let minute = num(2), lit(":"), let second = num(2) else { return nil }
    var nanos = 0
    if lit(".") {
        var digits = 0
        while i < b.count, b[i] >= 0x30, b[i] <= 0x39 {
            digits += 1
            guard digits <= 9 else { return nil }
            nanos = nanos * 10 + Int(b[i] - 0x30)
            i += 1
        }
        guard digits >= 1 else { return nil }
        for _ in digits..<9 { nanos *= 10 }
    }
    var offset = 0 // UTC からのずれ (秒)
    if !lit("Z") {
        let sign: Int
        if lit("+") { sign = 1 } else if lit("-") { sign = -1 } else { return nil }
        guard let oh = num(2), lit(":"), let om = num(2), oh <= 23, om <= 59 else { return nil }
        offset = sign * (oh * 3600 + om * 60)
    }
    guard i == b.count else { return nil } // 後ろに余分な文字が無い
    let leap = (year % 4 == 0 && year % 100 != 0) || year % 400 == 0
    let monthDays = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31]
    guard (1...12).contains(month), day >= 1, day <= monthDays[month - 1], hour <= 23, minute <= 59, second <= 59 else { return nil }
    // 1970-01-01 からの日数 (グレゴリオ暦。3 月を年の先頭にして数える)
    let y = month <= 2 ? year - 1 : year
    let era = (y >= 0 ? y : y - 399) / 400
    let yoe = y - era * 400
    let doy = (153 * (month + (month > 2 ? -3 : 9)) + 2) / 5 + day - 1
    let days = era * 146097 + yoe * 365 + yoe / 4 - yoe / 100 + doy - 719468
    let secs = days * 86400 + hour * 3600 + minute * 60 + second - offset
    return Date(timeIntervalSince1970: Double(secs) + Double(nanos) / 1e9)
}

/// 読んだ結果を解釈する。now を引数で受けるので、固定のデータと固定の時刻で確かめられる。
public func evaluate(_ source: StatusSource, now: Date) -> Evaluation {
    func unknown(_ r: UnknownReason, _ detail: String, status: PublicStatus? = nil, at: Date? = nil) -> Evaluation {
        Evaluation(health: .unknown, reason: r, status: status, updatedAt: at, age: at.map { now.timeIntervalSince($0) },
                   headline: "状態を確認できない", detail: detail)
    }
    let data: Data
    switch source {
    case .missing:
        return unknown(.missing, "公開用の状態ファイルが無い (導入されていない、まだ立ち上げていない、公開側を書けていない、のどれか。止まっているとは限らない)")
    case .unreadable(let why):
        return unknown(.unreadable(why), "公開用の状態ファイルを読めない: \(why)")
    case .data(let d):
        data = d
    }
    // 先に schema だけを読む (知らない版は、ほかの項目の形が違っていても「版が違う」と答える)
    struct Head: Decodable { var schema: Int }
    guard let head = try? JSONDecoder().decode(Head.self, from: data) else {
        return unknown(.badJSON, "公開用の状態ファイルの形式が正しくない (JSON として読めない、または schema が無い)")
    }
    guard head.schema == supportedSchema else {
        return unknown(.schema(head.schema), "公開用の状態ファイルの版 \(head.schema) は読めない (このアプリが読めるのは \(supportedSchema)。アプリを更新する)")
    }
    guard let st = try? JSONDecoder().decode(PublicStatus.self, from: data) else {
        return unknown(.badJSON, "公開用の状態ファイルの形式が正しくない (必要な項目が無い、または型が違う)")
    }
    guard let at = parseRFC3339(st.updatedAt) else {
        return unknown(.badTime(st.updatedAt), "更新時刻を読めない (\(st.updatedAt))", status: st)
    }
    let age = now.timeIntervalSince(at)
    if age < -futureSlack {
        return unknown(.future(-age), "更新時刻が今より \(formatDuration(-age)) 先 (時計が戻された可能性。新しいとは読まない)", status: st, at: at)
    }
    func done(_ h: Health, _ headline: String, _ detail: String) -> Evaluation {
        Evaluation(health: h, reason: nil, status: st, updatedAt: at, age: age, headline: headline, detail: detail)
    }
    switch st.state {
    case "stopped":
        return done(.stopped, "停止", "\(formatDuration(age)) 前に、片付けて終了したと記録している (そのあとの開始が公開側に書けていない場合も、この表示のまま)")
    case "cleanup_failed":
        return done(.stopped, "停止 (片付けに失敗)", "\(formatDuration(age)) 前に、feth の片付けに失敗して終了したと記録している (詳しくは sudo lovyanvpnctl status)")
    case "running":
        break
    default:
        return unknown(.state(st.state), "知らない状態 \"\(st.state)\" (アプリを更新する)", status: st, at: at)
    }
    guard let limit = freshLimit(intervalSec: st.intervalSec) else {
        return unknown(.badInterval(st.intervalSec ?? 0), "書く間隔 (interval_sec) の値 \(st.intervalSec ?? 0) が範囲外で、新しいかどうかを判断できない (止まっているとは限らない)", status: st, at: at)
    }
    if age > limit {
        return unknown(.stale(age), "公開用の状態ファイルの更新が \(formatDuration(age)) 前で止まっている (プロセスが居ない場合のほか、動いたまま公開側だけ書けていない場合もある。止まっているとは限らない)", status: st, at: at)
    }
    // ここから先は「最後の観測の時点 (updated_at) では動いていた」
    let dpState = st.dataplane?.state
    let dpDown = st.dataplane != nil && (dpState != "ok" || st.dataplane?.writeState == "error")
    if st.established != true {
        return done(.noLink, "未接続", "動いているが、使える鍵世代が無い (相手と繋がっていない)")
    }
    if dpDown {
        var what = "データ面が止まっている"
        if st.dataplane?.writeState == "error" && (dpState == "ok" || dpState == "error") {
            what = "データ面の書き込みが失敗し続けている"
        } else if dpState == "recovering" {
            what = "データ面を付け直している途中"
        }
        return done(.noLink, "接続中だが通信できない", "鍵はあるが、\(what) (dataplane=\(dpState ?? "?"))")
    }
    return done(.connected, "接続中", "")
}

/// 秒数を、短い日本語の長さにする (例: 3 秒 / 2 分 5 秒 / 1 時間 4 分 / 3 日 2 時間)。負の値は 0 秒。
public func formatDuration(seconds s0: Int64) -> String {
    let s = max(0, s0)
    switch s {
    case ..<60: return "\(s) 秒"
    case ..<3600: return "\(s / 60) 分 \(s % 60) 秒"
    case ..<86400: return "\(s / 3600) 時間 \(s % 3600 / 60) 分"
    default: return "\(s / 86400) 日 \(s % 86400 / 3600) 時間"
    }
}

/// 同じ整形を、浮動小数の秒数から行う (端数は切り捨て)。有限でなければ「?」。
/// Int64 に収まらない大きさは、変換すると異常終了するので、変換せずに Int64 の最大として扱う。
public func formatDuration(_ seconds: TimeInterval) -> String {
    guard seconds.isFinite else { return "?" }
    let whole = max(0, seconds.rounded(.down))
    return formatDuration(seconds: Int64(exactly: whole) ?? Int64.max)
}

/// パネルの 1 行 (項目名と値)。
public struct PanelRow: Equatable {
    public var label: String
    public var value: String
}

/// パネルに出す項目を作る (状態は Evaluation の headline / detail を別に出す)。
/// 状態を確認できない場合に内容が残っていれば、それは今の状態ではなく「最後に読めた内容」。
public func panelRows(_ ev: Evaluation) -> [PanelRow] {
    guard let st = ev.status else { return [] }
    var rows: [PanelRow] = []
    rows.append(PanelRow(label: "役割", value: st.role ?? "?"))
    if st.effectiveMTUValue != nil || st.mtuValue != nil {
        let eff = st.effectiveMTUValue ?? st.mtuValue ?? 0
        let cfg = st.mtuValue ?? 0
        let val = (cfg > 0 && eff != cfg) ? "\(eff) (実効 / 上限 \(cfg))" : "\(eff)"
        rows.append(PanelRow(label: "MTU", value: val))
    }
    let peer = st.peer ?? ""
    rows.append(PanelRow(label: "相手", value: peer.isEmpty ? "(まだ無い)" : peer))
    if let age = st.sessionAgeSec {
        rows.append(PanelRow(label: "鍵世代", value: "\(st.handshakesOK ?? 0) 個目、できてから \(formatDuration(seconds: age))"))
    } else {
        rows.append(PanelRow(label: "鍵世代", value: "なし"))
    }
    if let dp = st.dataplane {
        var v = "\(dp.state ?? "?") (書き込み \(dp.writeState ?? "?"))"
        let counts: [(String, UInt64?)] = [("読み取りの失敗", dp.readErrorCount), ("書き込みの失敗", dp.writeErrorCount),
                                           ("付け直し", dp.reattachCount), ("付け直しの失敗", dp.reattachFailCount)]
        let nonzero = counts.compactMap { (n, c) in (c ?? 0) > 0 ? "\(n) \(c!)" : nil }
        if !nonzero.isEmpty { v += " / " + nonzero.joined(separator: "・") }
        rows.append(PanelRow(label: "データ面", value: v))
    } else {
        rows.append(PanelRow(label: "データ面", value: "(情報なし)"))
    }
    if let age = ev.age {
        rows.append(PanelRow(label: "最後の更新", value: age >= 0 ? "\(formatDuration(age)) 前" : "\(formatDuration(-age)) 先"))
    } else {
        rows.append(PanelRow(label: "最後の更新", value: "? (\(st.updatedAt))"))
    }
    rows.append(PanelRow(label: "版", value: "\(st.version ?? "?") src=\(st.src ?? "?")"))
    return rows
}
