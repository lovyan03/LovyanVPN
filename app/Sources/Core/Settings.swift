import Foundation

// 設定の表示と編集 (接続先の一覧・待ち受けのポート)。画面 (Sources/App) から独立していて、Tests/ で確かめる。
//
//   - 表示: 公開用の状態ファイルの endpoints (initiator) / listen (responder) を読む。管理者の確認は要らない。
//     出ているのは「動いているサービスが起動時に読んだ値」で、設定ファイルを書き換えても、再起動するまで変わらない。
//   - 編集: 適用は root 側の lovyanvpnctl set-endpoints / set-listen が行う (Ctl.swift)。root 側が同じ検査をもう一度行うが、
//     このアプリも、ここの検査を通った値だけを渡す。検査の基準は root 側 (cmd/lovyanvpn/setconf.go の
//     parseEndpointList / parseEndpoint / parsePort / checkDNSName) と揃えてある。形の違う入力は、直さずに断る
//     (空白を削る・大文字を直す、などをしない。渡した文字列が、そのまま設定に書かれる)。
//   - 鍵・PSK・トンネルのアドレス・インターフェース名は、ここでは扱わない (公開用の状態ファイルにも無い)。

/// 接続先の件数の上限 (root 側の maxEndpoints と同じ)。
public let maxEndpoints = 16
/// 接続先 1 件の長さの上限 (root 側の maxEndpointLen と同じ: DNS 名 253 + 「:」+ ポート 5 桁)。
public let maxEndpointLen = 253 + 1 + 5
/// 内側 MTU の許容範囲と既定値 (root 側 tunnel.MinMTU / MaxMTU / config.DefaultMTU と同じ)。
public let minMTU = 576
public let maxMTU = 1500
public let defaultMTU = 1400
/// 設定画面に出す MTU プリセット (値と用途の短い説明)。
public let mtuPresets: [(mtu: Int, label: String)] = [
    (1400, "標準"),
    (1280, "Wi-Fi・PPPoE"),
    (1200, "海外・狭MTU"),
]

/// 公開用の状態ファイルの、設定の 1 項目。型が違っていても、ファイル全体の読み取りは失敗させない
/// (設定の項目が読めないことを理由に、状態の表示まで「確認できない」にしない)。
public enum Lenient<T: Decodable & Equatable>: Decodable, Equatable {
    case value(T)
    case invalid   // 項目は在るが、期待する型でない

    public init(from decoder: Decoder) throws {
        if let v = try? decoder.singleValueContainer().decode(T.self) {
            self = .value(v)
        } else {
            self = .invalid
        }
    }
}

/// 編集できる設定の種類 (役割で決まる)。
public enum SettingsKind: Equatable {
    case endpoints   // initiator: 接続先の一覧
    case listen      // responder: 待ち受けのポート
}

/// 公開用の状態ファイルから読んだ設定。
public struct SettingsInfo: Equatable {
    public enum Content: Equatable {
        case endpoints([String])               // 設定に書いてある文字列のまま
        case listen(raw: String, port: Int?)   // port が nil = 「アドレス:ポート」として読めない
        case unavailable                       // 表示できる値が無い (理由は note)
    }
    public var content: Content
    /// 編集できる種類。役割が分からなければ nil (どちらのコマンドを使うか決められない)。
    public var editable: SettingsKind?
    /// 値が無い・読めない理由 (値を表示できるときは空)。
    public var note: String
}

/// 値を表示するときに添える断り書き。
public let settingsBasisNote = "動いているサービスが起動時に読んだ値 (適用しても、再起動するまでここは変わらない)"

/// 「アドレス:ポート」の listen からポートを取り出す (最後の : より後ろ。形が違えば nil)。
public func listenPort(fromListen raw: String) -> Int? {
    guard let i = raw.lastIndex(of: ":") else { return nil }
    return parsePortStrict(String(raw[raw.index(after: i)...]))
}

/// 読んだ結果から、設定の欄に出す内容を作る。
public func settingsInfo(_ ev: Evaluation) -> SettingsInfo {
    guard let st = ev.status else {
        return SettingsInfo(content: .unavailable, editable: nil,
                            note: "公開用の状態ファイルを読めていないので、設定を表示できない (役割が分からないので、編集もできない)")
    }
    let old = "サービスが古い可能性: 設定を公開するのは stage1-14 以降"
    switch st.role {
    case "initiator":
        switch st.endpoints {
        case .value(let list)? where !list.isEmpty:
            return SettingsInfo(content: .endpoints(list), editable: .endpoints, note: "")
        case .invalid?:
            return SettingsInfo(content: .unavailable, editable: .endpoints,
                                note: "接続先の項目 (endpoints) を読めない: 文字列の一覧でない (サービスとアプリの版が合っていない可能性)")
        default:
            return SettingsInfo(content: .unavailable, editable: .endpoints,
                                note: "接続先の項目 (endpoints) が公開用の状態ファイルに無い (\(old)。接続先が 1 件も設定されていない場合も、こう出る)")
        }
    case "responder":
        switch st.listen {
        case .value(let raw)? where !raw.isEmpty:
            return SettingsInfo(content: .listen(raw: raw, port: listenPort(fromListen: raw)), editable: .listen, note: "")
        case .invalid?:
            return SettingsInfo(content: .unavailable, editable: .listen,
                                note: "待ち受けの項目 (listen) を読めない: 文字列でない (サービスとアプリの版が合っていない可能性)")
        default:
            return SettingsInfo(content: .unavailable, editable: .listen,
                                note: "待ち受けの項目 (listen) が公開用の状態ファイルに無い (\(old))")
        }
    default:
        return SettingsInfo(content: .unavailable, editable: nil,
                            note: "役割 (role) が \"\(st.role ?? "無い")\" で、initiator でも responder でもないので、設定を表示できない")
    }
}

/// 設定の欄の表示 (項目名と値)。値が無いときは空 (理由は SettingsInfo.note)。
/// 一覧は maxEndpoints 件まで出し、それより多ければ残りの件数だけを出す (root 側が受ける上限を超える内容は、参考にならない)。
public func settingsRows(_ info: SettingsInfo) -> [PanelRow] {
    switch info.content {
    case .unavailable:
        return []
    case .endpoints(let list):
        var rows = list.prefix(maxEndpoints).enumerated().map { PanelRow(label: "接続先 \($0.offset + 1)", value: $0.element) }
        if list.count > maxEndpoints {
            rows.append(PanelRow(label: "接続先 (ほか)", value: "あと \(list.count - maxEndpoints) 件 (上限の \(maxEndpoints) 件を超えている)"))
        }
        return rows
    case .listen(let raw, let port):
        guard let port = port else {
            return [PanelRow(label: "待ち受け", value: "\(raw) (「アドレス:ポート」として読めない)")]
        }
        // 束縛するアドレスの指定がある場合は、設定の文字列も出す (アプリが変えるのはポートだけ)
        return [PanelRow(label: "待ち受けポート", value: raw == ":\(port)" ? "\(port)" : "\(port) (設定は \(raw)。アドレスの部分は変えない)")]
    }
}

// ---------------------------------------------------------------- 編集する内容と検査

/// 編集中の接続先 1 件 (ホストとポートを別の欄で持つ)。
public struct EndpointRow: Equatable {
    public var host: String
    public var port: String

    public init(host: String, port: String) {
        self.host = host
        self.port = port
    }
}

/// 設定の「ホスト:ポート」を、編集用にホストとポートへ分ける (最後の : で分ける。: が無ければ全体をホストに入れる)。
/// 分けるだけで、直さない。正しい形かどうかは validateEndpoints が見る。
public func splitEndpoint(_ e: String) -> EndpointRow {
    guard let i = e.lastIndex(of: ":") else { return EndpointRow(host: e, port: "") }
    return EndpointRow(host: String(e[..<i]), port: String(e[e.index(after: i)...]))
}

/// 検査で弾いた理由 (1 つ以上)。
public struct SettingsRejection: Error, Equatable {
    public var reasons: [String]
}

/// 検査を通った接続先の一覧。作れるのは validateEndpoints だけ (このファイルの外からは作れない)。
public struct ValidatedEndpoints: Equatable {
    public let items: [String]
    /// lovyanvpnctl set-endpoints に渡す 1 つの引数 (カンマ区切り)。
    public var argument: String { items.joined(separator: ",") }

    fileprivate init(items: [String]) { self.items = items }
}

/// 検査を通った待ち受けのポート。作れるのは validateListenPort だけ。
public struct ValidatedPort: Equatable {
    public let port: Int
    /// lovyanvpnctl set-listen に渡す 1 つの引数。
    public var argument: String { String(port) }

    fileprivate init(port: Int) { self.port = port }
}

/// 検査を通った MTU (576〜1500)。作れるのは validateMTU だけ。
public struct ValidatedMTU: Equatable {
    public let mtu: Int
    /// lovyanvpnctl set-mtu に渡す 1 つの引数。
    public var argument: String { String(mtu) }

    fileprivate init(mtu: Int) { self.mtu = mtu }
}

/// MTU を表す 10 進の整数 (576〜1500) だけを受ける。符号・空白・先頭の 0・ASCII の数字以外は受けない。
public func parseMTUStrict(_ s: String) -> Int? {
    let b = Array(s.utf8)
    guard !b.isEmpty, b.count <= 4, b[0] != 0x30 else { return nil }
    var n = 0
    for c in b {
        guard c >= 0x30, c <= 0x39 else { return nil }
        n = n * 10 + Int(c - 0x30)
    }
    return (minMTU...maxMTU).contains(n) ? n : nil
}

/// 入力した MTU を検査する (576〜1500 の半角整数のみ)。
public func validateMTU(_ s: String) -> Result<ValidatedMTU, SettingsRejection> {
    if s.isEmpty { return .failure(SettingsRejection(reasons: ["MTU が空"])) }
    if hasWhitespace(s) { return .failure(SettingsRejection(reasons: ["空白か改行が入っている (前後の空白も入れない)"])) }
    guard let m = parseMTUStrict(s) else {
        return .failure(SettingsRejection(reasons: ["MTU \"\(s)\" は \(minMTU)〜\(maxMTU) の整数でない (先頭の 0・符号・全角の数字は使えない)"]))
    }
    return .success(ValidatedMTU(mtu: m))
}

/// ポートを表す 10 進の整数 (1〜65535) だけを受ける。符号・空白・先頭の 0・ASCII の数字以外 (全角の数字など) は受けない。
public func parsePortStrict(_ s: String) -> Int? {
    let b = Array(s.utf8)
    guard !b.isEmpty, b.count <= 5, b[0] != 0x30 else { return nil }
    var n = 0
    for c in b {
        guard c >= 0x30, c <= 0x39 else { return nil }
        n = n * 10 + Int(c - 0x30)
    }
    return (1...65535).contains(n) ? n : nil
}

/// IPv4 のアドレス (10 進の 4 つ組。各部は 0〜255 で、先頭に余分な 0 を付けない) か。
func isIPv4(_ host: String) -> Bool {
    let parts = host.utf8.split(separator: UInt8(ascii: "."), omittingEmptySubsequences: false)
    guard parts.count == 4 else { return false }
    for p in parts {
        guard (1...3).contains(p.count), p.allSatisfy({ $0 >= 0x30 && $0 <= 0x39 }), p.count == 1 || p.first != 0x30 else { return false }
        guard p.reduce(0, { $0 * 10 + Int($1 - 0x30) }) <= 255 else { return false }
    }
    return true
}

/// host が DNS 名として正しい形か。よければ nil、だめなら理由。
/// 全体で 253 文字以内、. で区切った各ラベルが 1〜63 文字の英数字と - で、- で始まらず・終わらない。末尾の . は受けない。
/// 最後のラベルが数字だけのもの (1.2.3 や 256.1.1.1 のような、アドレスの書き損じ) も受けない。
func dnsNameProblem(_ host: String) -> String? {
    let b = Array(host.utf8)
    if b.count > 253 { return "ホストの名前が長すぎる (253 文字まで)" }
    let shape = "ホスト \"\(host)\" は DNS 名としても IPv4 のアドレスとしても正しい形でない"
    let labels = b.split(separator: UInt8(ascii: "."), omittingEmptySubsequences: false)
    for l in labels {
        guard let first = l.first, let last = l.last, l.count <= 63, first != UInt8(ascii: "-"), last != UInt8(ascii: "-") else { return shape }
        for c in l {
            let alnum = (c >= 0x61 && c <= 0x7a) || (c >= 0x41 && c <= 0x5a) || (c >= 0x30 && c <= 0x39)
            if !alnum && c != UInt8(ascii: "-") { return "ホスト \"\(host)\" に使えない文字がある (半角の英数字と - と . だけ)" }
        }
    }
    if let tail = labels.last, tail.allSatisfy({ $0 >= 0x30 && $0 <= 0x39 }) { return shape }
    return nil
}

private func hasWhitespace(_ s: String) -> Bool {
    s.unicodeScalars.contains { CharacterSet.whitespacesAndNewlines.contains($0) || CharacterSet.controlCharacters.contains($0) }
}

/// 接続先 1 件を検査する。よければ、重複を見分けるための形 (名前は小文字、ポートは数値)。だめなら理由。
func checkEndpointRow(_ row: EndpointRow) -> Result<String, SettingsRejection> {
    var why: [String] = []
    if row.host.isEmpty { why.append("ホストが空") }
    if row.port.isEmpty { why.append("ポートが空") }
    if hasWhitespace(row.host) || hasWhitespace(row.port) {
        why.append("空白か改行が入っている (前後の空白も入れない)")
    }
    if !why.isEmpty { return .failure(SettingsRejection(reasons: why)) }
    if row.host.contains(where: { ":[]".contains($0) }) {
        why.append("ホストに : や [ ] は使えない (IPv6 のアドレスは使えない: このトンネルの UDP は IPv4 だけ。ポートはポートの欄に入れる)")
    } else if !isIPv4(row.host), let p = dnsNameProblem(row.host) {
        why.append(p)
    }
    let port = parsePortStrict(row.port)
    if port == nil { why.append("ポート \"\(row.port)\" は 1〜65535 の整数でない (先頭の 0・符号・全角の数字は使えない)") }
    if why.isEmpty && row.host.utf8.count + 1 + row.port.utf8.count > maxEndpointLen {
        why.append("長すぎる (1 件は \(maxEndpointLen) 文字まで)")
    }
    guard why.isEmpty, let p = port else { return .failure(SettingsRejection(reasons: why)) }
    return .success("\(row.host.lowercased()):\(p)")
}

/// 編集した接続先の一覧を検査する。1〜maxEndpoints 件で、各件が「ホスト:ポート」の形 (ホストは IPv4 のアドレスか DNS 名、
/// ポートは 1〜65535) で、重複が無いこと (名前の大文字と小文字の違いは、同じ接続先と見なす)。
/// 弾く場合は、理由を全て返す (どの件かを添える)。通った場合だけ、渡す値 (ValidatedEndpoints) ができる。
public func validateEndpoints(_ rows: [EndpointRow]) -> Result<ValidatedEndpoints, SettingsRejection> {
    if rows.isEmpty { return .failure(SettingsRejection(reasons: ["接続先が 1 件も無い (1 件以上が要る)"])) }
    var why: [String] = []
    if rows.count > maxEndpoints { why.append("接続先が多すぎる (\(rows.count) 件。\(maxEndpoints) 件まで)") }
    var seen: [String: Int] = [:]
    for (i, row) in rows.enumerated() {
        switch checkEndpointRow(row) {
        case .failure(let r):
            why += r.reasons.map { "\(i + 1) 件目: \($0)" }
        case .success(let key):
            if let prev = seen[key] {
                why.append("\(i + 1) 件目: \(prev + 1) 件目と重複している (\(row.host):\(row.port))")
            } else {
                seen[key] = i
            }
        }
    }
    if !why.isEmpty { return .failure(SettingsRejection(reasons: why)) }
    return .success(ValidatedEndpoints(items: rows.map { "\($0.host):\($0.port)" }))
}

/// カンマ区切りの 1 つの文字列を、同じ基準で検査する (実行の直前の確かめと、--dump の確認用)。
public func validateEndpointArgument(_ s: String) -> Result<ValidatedEndpoints, SettingsRejection> {
    if s.isEmpty { return validateEndpoints([]) }
    return validateEndpoints(s.split(separator: ",", omittingEmptySubsequences: false).map { splitEndpoint(String($0)) })
}

/// 編集した待ち受けのポートを検査する。
public func validateListenPort(_ s: String) -> Result<ValidatedPort, SettingsRejection> {
    if s.isEmpty { return .failure(SettingsRejection(reasons: ["ポートが空"])) }
    guard let p = parsePortStrict(s) else {
        return .failure(SettingsRejection(reasons: ["ポート \"\(s)\" は 1〜65535 の整数でない (空白・先頭の 0・符号・全角の数字は使えない)"]))
    }
    return .success(ValidatedPort(port: p))
}
