import Foundation
import AVFoundation

// 公開用の状態ファイルの解釈と、lovyanvpnctl の実行の試験。XCTest を使わない (swiftc だけで作って動かせる)。
// 実ファイル・実物の lovyanvpnctl・管理者の確認は使わない: 状態は固定のデータと固定の時刻、lovyanvpnctl は一時ディレクトリの代役。
//   app/test.sh が作って実行する。終了コード: 0 = 全部合格 / 1 = 不合格あり

var okCount = 0, ngCount = 0
func check(_ cond: Bool, _ name: String, _ detail: @autoclosure () -> String = "") {
    if cond {
        okCount += 1
        print("ok   \(name)")
    } else {
        ngCount += 1
        print("FAIL \(name)")
        let d = detail()
        if !d.isEmpty { print("     | \(d)") }
    }
}

// ---------------------------------------------------------------- 固定のデータ

/// 実機 (stage1-13) が書いた内容そのまま。
let realSample = """
{
  "schema": 1,
  "version": "stage1-13",
  "src": "02b6ad4bd6630256",
  "pid": 12117,
  "role": "responder",
  "state": "running",
  "updated_at": "2026-11-17T22:54:16.584343+09:00",
  "interval_sec": 5,
  "established": true,
  "peer": "198.51.100.7:59440",
  "session_age_sec": 71,
  "handshakes_ok": 4,
  "wake_count": 0,
  "dataplane": {
    "state": "ok",
    "write_state": "ok",
    "read_error_count": 0,
    "write_error_count": 0,
    "reattach_count": 0,
    "reattach_fail_count": 0
  }
}
"""
let sampleTime = parseRFC3339("2026-11-17T22:54:16.584343+09:00")!

/// realSample の一部を書き換えた JSON を作る。
func sample(_ edits: [String: Any?]) -> StatusSource {
    var obj = try! JSONSerialization.jsonObject(with: Data(realSample.utf8)) as! [String: Any]
    for (k, v) in edits {
        if k.hasPrefix("dataplane.") {
            var dp = obj["dataplane"] as! [String: Any]
            dp[String(k.dropFirst("dataplane.".count))] = v
            obj["dataplane"] = dp
        } else if let v = v {
            obj[k] = v
        } else {
            obj.removeValue(forKey: k)
        }
    }
    return .data(try! JSONSerialization.data(withJSONObject: obj))
}
func at(_ offset: TimeInterval) -> Date { sampleTime.addingTimeInterval(offset) }
let real = StatusSource.data(Data(realSample.utf8))

// ---------------------------------------------------------------- 時刻の読み取り

check(parseRFC3339("2026-11-17T13:54:16Z") != nil, "時刻: 小数部なし・Z")
check(abs(parseRFC3339("2026-11-17T22:54:16.584343+09:00")!.timeIntervalSince(parseRFC3339("2026-11-17T13:54:16Z")!) - 0.584343) < 1e-4, "時刻: 小数部 6 桁・+09:00 が同じ瞬間")
check(parseRFC3339("2026-11-17T22:54:16.5+09:00") != nil && parseRFC3339("2026-11-17T22:54:16.123456789+09:00") != nil, "時刻: 小数部 1 桁と 9 桁")
for bad in ["", "garbage", "2026-11-17", "2026-11-17T22:54:16", "2026-11-17T22:54:16.+09:00", "2026-11-17T22:54:16.1234567890Z", "2026-13-40T99:99:99Z"] {
    check(parseRFC3339(bad) == nil, "時刻: 読めない形 \"\(bad)\"")
}

// 厳密さ: 文字列の全体が RFC 3339 で、暦のうえでも正しいこと。補正・部分一致で受け取らない
for (bad, why) in [("2026-11-17T00:00:00Zjunk", "末尾の余分な文字"), ("2026-02-30T00:00:00Z", "暦に無い日 (2 月 30 日)"), ("2026-11-17T24:00:00Z", "24 時"),
                   (" 2026-11-17T00:00:00Z", "先頭の空白"), ("2026-11-17T00:00:00Z\n", "末尾の改行"), ("2026-11-17T00:00:00+09:00x", "オフセットのあとの余分な文字"),
                   ("2026-11-17T00:00:00.5Zjunk", "小数つきで末尾の余分な文字"), ("2026-02-29T00:00:00Z", "平年の 2 月 29 日"), ("2100-02-29T00:00:00Z", "100 で割れる年の 2 月 29 日"),
                   ("2026-04-31T00:00:00Z", "4 月 31 日"), ("2026-00-10T00:00:00Z", "0 月"), ("2026-13-01T00:00:00Z", "13 月"), ("2026-11-00T00:00:00Z", "0 日"),
                   ("2026-11-17T23:60:00Z", "60 分"), ("2026-11-17T23:59:60Z", "60 秒"), ("2026-11-17T00:00:00+24:00", "オフセット 24 時"),
                   ("2026-11-17T00:00:00+09:60", "オフセット 60 分"), ("2026-11-17T00:00:00+0900", "オフセットに : が無い"), ("2026-11-17T00:00:00+09", "オフセットが時だけ"),
                   ("2026-11-17 00:00:00Z", "T の代わりに空白"), ("2026-11-17t00:00:00z", "小文字の t と z"), ("26-11-17T00:00:00Z", "年が 2 桁"),
                   ("2026-1-17T00:00:00Z", "月が 1 桁"), ("2026-11-17T0:00:00Z", "時が 1 桁"), ("+2026-11-17T00:00:00Z", "年に符号"),
                   ("2026-11-17T00:00:00,5Z", "小数点がコンマ"), ("２０２６-11-17T00:00:00Z", "全角の数字"), ("2026-11-17T00:00:00ZZ", "Z が 2 つ"),
                   ("2026-11-17T00:00:00Z+09:00", "Z とオフセットの両方"), ("2026-11-17T00:00:00", "オフセットなし"), ("2026-11-17T00:00Z", "秒なし")] {
    check(parseRFC3339(bad) == nil, "時刻の厳密さ: \(why) は読まない", "\(String(describing: parseRFC3339(bad)))")
}
// 正しい形は、引き続き読む (Go が書く小数 0〜9 桁と、正当なオフセット)。値も確かめる
do {
    let base = parseRFC3339("2026-11-17T13:54:16Z")
    check(base?.timeIntervalSince1970 == 1794923656, "時刻の値: 2026-11-17T13:54:16Z は 1794923656", "\(String(describing: base?.timeIntervalSince1970))")
    check(parseRFC3339("1970-01-01T00:00:00Z")?.timeIntervalSince1970 == 0 && parseRFC3339("2000-01-01T00:00:00Z")?.timeIntervalSince1970 == 946684800
          && parseRFC3339("1969-12-31T23:59:59Z")?.timeIntervalSince1970 == -1, "時刻の値: 1970・2000・1969 の基準点")
    for frac in ["", ".5", ".58", ".584", ".5843", ".58434", ".584343", ".5843430", ".58434300", ".584343000"] {
        let d = parseRFC3339("2026-11-17T22:54:16\(frac)+09:00")
        let want = 1794923656 + (Double("0" + frac) ?? 0)
        check(d != nil && abs(d!.timeIntervalSince1970 - want) < 1e-5, "時刻: 小数 \(max(0, frac.count - 1)) 桁 (+09:00)", "\(String(describing: d?.timeIntervalSince1970)) / \(want)")
    }
    check(parseRFC3339("2026-11-17T08:54:16-05:00") == base && parseRFC3339("2026-11-17T19:39:16+05:45") == base
          && parseRFC3339("2026-11-17T13:54:16+00:00") == base && parseRFC3339("2026-11-17T13:54:16-00:00") == base
          && parseRFC3339("2026-11-18T03:54:16+14:00") == base && parseRFC3339("2026-11-17T01:54:16-12:00") == base, "時刻: 正当なオフセット (負・45 分・±00:00・+14:00・-12:00) が同じ瞬間")
    check(parseRFC3339("2024-02-29T00:00:00Z")?.timeIntervalSince1970 == 1709164800 && parseRFC3339("2000-02-29T12:00:00Z") != nil, "時刻: うるう年の 2 月 29 日は読む")
    check(parseRFC3339("2026-12-31T23:59:59.999999999Z") != nil && parseRFC3339("2026-01-01T00:00:00Z") != nil, "時刻: 範囲の端 (23:59:59.999999999・1 月 1 日)")
    // 標準の書式の読み取りと、正しい入力で同じ瞬間になること
    let fmt = ISO8601DateFormatter()
    fmt.formatOptions = [.withInternetDateTime]
    for t in ["2026-11-17T22:54:16+09:00", "1999-12-31T23:59:59Z", "2024-02-29T06:30:00-08:00", "2038-01-19T03:14:08Z", "1901-03-01T00:00:00Z"] {
        check(parseRFC3339(t) != nil && parseRFC3339(t) == fmt.date(from: t), "時刻: 標準の読み取りと同じ瞬間 (\(t))")
    }
}
// 不正な時刻の内容は「確認できない」(新しい running・established でも、接続中にしない)
for bad in ["2026-11-17T22:54:16.584343+09:00junk", "2026-02-30T00:00:00Z", "2026-11-17T24:00:00Z"] {
    let ev = evaluate(sample(["updated_at": bad]), now: (parseRFC3339("2026-11-17T22:54:16.584343+09:00") ?? Date()).addingTimeInterval(1))
    check(ev.health == .unknown && ev.reason == .badTime(bad) && ev.age == nil, "不正な更新時刻 \"\(bad)\" → unknown (接続中にしない)", "\(ev)")
    check(panelRows(ev).contains { $0.label == "最後の更新" && $0.value == "? (\(bad))" }, "不正な更新時刻 \"\(bad)\": パネルは経過を出さない")
}

// ---------------------------------------------------------------- 解釈

// 新鮮な接続中
do {
    let ev = evaluate(real, now: at(3))
    check(ev.health == .connected && ev.reason == nil && ev.headline == "接続中", "新鮮な接続中 → connected", "\(ev)")
    check(ev.status?.role == "responder" && ev.status?.pid == 12117 && ev.status?.sessionAgeSec == 71 && ev.status?.handshakesOK == 4
          && ev.status?.dataplane?.writeState == "ok" && ev.status?.intervalSec == 5, "新鮮な接続中: 項目を読めている", "\(String(describing: ev.status))")
    check(abs((ev.age ?? -1) - 3) < 0.001, "新鮮な接続中: 経過は 3 秒")
    let rows = panelRows(ev)
    let text = rows.map { "\($0.label)=\($0.value)" }.joined(separator: "\n")
    check(rows.map { $0.label } == ["役割", "相手", "鍵世代", "データ面", "最後の更新", "版"], "パネルの項目の並び", text)
    check(text.contains("役割=responder") && text.contains("相手=198.51.100.7:59440") && text.contains("鍵世代=4 個目、できてから 1 分 11 秒")
          && text.contains("データ面=ok (書き込み ok)") && text.contains("最後の更新=3 秒 前") && text.contains("版=stage1-13 src=02b6ad4bd6630256"), "パネルの値", text)
}
// 境界: 間隔 5 秒なら 20 秒まで新しい。今より 5 秒先まで許す
check(evaluate(real, now: at(20)).health == .connected, "鮮度の境界: 20 秒ちょうどは新しい")
check(evaluate(real, now: at(-5)).health == .connected, "鮮度の境界: 5 秒先ちょうどは新しい")
check(evaluate(sample(["interval_sec": 0.2]), now: at(5.5)).health == .connected, "間隔 0.2 秒: 5.6 秒まで新しい")
if case .stale(let age)? = evaluate(sample(["interval_sec": 0.2]), now: at(5.7)).reason { check(abs(age - 5.7) < 0.001, "間隔 0.2 秒: 5.7 秒は古い") } else { check(false, "間隔 0.2 秒: 5.7 秒は古い") }
check(evaluate(sample(["interval_sec": nil]), now: at(20)).health == .connected && evaluate(sample(["interval_sec": nil]), now: at(21)).health == .unknown, "間隔が無い: 既定の 5 秒で数える")
check(evaluate(sample(["interval_sec": -3]), now: at(21)).health == .unknown && evaluate(sample(["interval_sec": 0]), now: at(21)).health == .unknown, "間隔が 0 以下: 既定の 5 秒で数える")

// 数値の境界: 書く間隔が範囲外なら、鮮度を決められないので「確認できない」(どれだけ古い内容も新しいと読まない)
do {
    check(freshLimit(intervalSec: 5) == 20 && freshLimit(intervalSec: nil) == 20 && freshLimit(intervalSec: 0) == 20 && freshLimit(intervalSec: -1e308) == 20, "鮮度の範囲: 通常と既定")
    check(freshLimit(intervalSec: 1e308) == nil && freshLimit(intervalSec: .infinity) == nil && freshLimit(intervalSec: -.infinity) == nil && freshLimit(intervalSec: .nan) == nil
          && freshLimit(intervalSec: Double.greatestFiniteMagnitude) == nil && freshLimit(intervalSec: 9_223_372_037) == nil, "鮮度の範囲: 範囲外の間隔は決められない")
    check(freshLimit(intervalSec: maxIntervalSec) != nil && freshLimit(intervalSec: maxIntervalSec)!.isFinite, "鮮度の範囲: 書き手が出せる最大の間隔は有限")
    let y2000 = sample(["updated_at": "2000-01-01T00:00:00Z", "interval_sec": 1e308])
    let ev = evaluate(y2000, now: at(0))
    check(ev.health == .unknown && ev.reason == .badInterval(1e308) && !ev.headline.contains("接続中"), "interval_sec=1e308 で 2000 年の running → unknown (接続中にしない)", "\(ev)")
    check(ev.detail.contains("止まっているとは限らない") && ev.status != nil && panelRows(ev).count == 6, "interval_sec が範囲外: 停止と断定せず、最後に読めた内容は参考として残る")
    check(evaluate(sample(["interval_sec": 1e308]), now: at(1)).health == .unknown, "interval_sec=1e308 は、更新が新しくても unknown")
    check(evaluate(sample(["interval_sec": 1e10]), now: at(1)).reason == .badInterval(1e10), "interval_sec が time.Duration の範囲外 (1e10 秒) → unknown")
    check(evaluate(sample(["interval_sec": 3600]), now: at(10000)).health == .connected && evaluate(sample(["interval_sec": 3600]), now: at(10806)).health == .unknown, "interval_sec=3600: 3 回分 + 5 秒で数える")
    check(evaluate(sample(["state": "stopped", "established": false, "interval_sec": 1e308]), now: at(2)).health == .stopped, "stopped は、間隔が範囲外でも停止の記録として読む (鮮度を使わない)")
    check(evaluate(.data(Data(realSample.replacingOccurrences(of: "\"interval_sec\": 5", with: "\"interval_sec\": 1e400").utf8)), now: at(1)).health == .unknown, "interval_sec=1e400 (倍精度に収まらない) → unknown")
}
// 数値の境界: 大きすぎる・負の数値でも、表示の組み立てが異常終了しない
do {
    let ev = evaluate(sample(["session_age_sec": Int64.max]), now: at(1))
    let row = panelRows(ev).first { $0.label == "鍵世代" }?.value ?? ""
    check(ev.health == .connected && row == "4 個目、できてから 106751991167300 日 15 時間", "session_age_sec=Int64 の最大: 落ちずに表示する", row)
    check(panelRows(evaluate(sample(["session_age_sec": Int64.min]), now: at(1))).contains { $0.value == "4 個目、できてから 0 秒" }, "session_age_sec=Int64 の最小: 0 秒")
    check(panelRows(evaluate(sample(["session_age_sec": -5]), now: at(1))).contains { $0.value == "4 個目、できてから 0 秒" }, "session_age_sec が負: 0 秒")
    func raw(_ old: String, _ new: String) -> StatusSource { .data(Data(realSample.replacingOccurrences(of: old, with: new).utf8)) }
    for (name, src) in [("session_age_sec=Int64 の最大 + 1", raw("\"session_age_sec\": 71", "\"session_age_sec\": 9223372036854775808")),
                        ("session_age_sec=1e30", raw("\"session_age_sec\": 71", "\"session_age_sec\": 1e30")),
                        ("session_age_sec=1.5", raw("\"session_age_sec\": 71", "\"session_age_sec\": 1.5")),
                        ("handshakes_ok=-1", raw("\"handshakes_ok\": 4", "\"handshakes_ok\": -1")),
                        ("handshakes_ok=UInt64 の最大 + 1", raw("\"handshakes_ok\": 4", "\"handshakes_ok\": 18446744073709551616")),
                        ("pid=1e30", raw("\"pid\": 12117", "\"pid\": 1e30")),
                        ("schema=1e30", raw("\"schema\": 1", "\"schema\": 1e30")),
                        ("read_error_count=1e400", raw("\"read_error_count\": 0", "\"read_error_count\": 1e400"))] {
        let e = evaluate(src, now: at(1))
        check(e.health == .unknown && e.reason == .badJSON && panelRows(e).isEmpty, "型に収まらない数値 (\(name)) → unknown (落ちない)", "\(e)")
    }
    let big = evaluate(raw("\"handshakes_ok\": 4", "\"handshakes_ok\": 18446744073709551615"), now: at(1))
    check(panelRows(big).contains { $0.value.hasPrefix("18446744073709551615 個目") }, "handshakes_ok=UInt64 の最大: 落ちずに表示する")
    let counts = evaluate(raw("\"reattach_count\": 0", "\"reattach_count\": 18446744073709551615"), now: at(1))
    check(panelRows(counts).contains { $0.value.contains("付け直し 18446744073709551615") }, "データ面の回数が UInt64 の最大: 落ちずに表示する")
    // 経過が極端に大きい・小さい内容 (年 0000・9999) でも、表示まで落ちない
    for (t, h) in [("0000-01-01T00:00:00Z", Health.unknown), ("9999-12-31T23:59:59Z", Health.unknown)] {
        let e = evaluate(sample(["updated_at": t]), now: at(0))
        check(e.health == h && panelRows(e).count == 6 && !e.detail.isEmpty, "更新時刻 \(t): 落ちずに unknown", "\(e)")
    }
}

// 動いているが接続中ではない
do {
    let ev = evaluate(sample(["established": false, "peer": "", "session_age_sec": NSNull()]), now: at(1))
    check(ev.health == .noLink && ev.headline == "未接続", "新鮮な running・鍵世代なし → noLink (未接続)", "\(ev)")
    let text = panelRows(ev).map { "\($0.label)=\($0.value)" }.joined(separator: "\n")
    check(text.contains("相手=(まだ無い)") && text.contains("鍵世代=なし"), "未接続のパネル", text)
}
check(evaluate(sample(["established": nil]), now: at(1)).health == .noLink, "established が無い → 接続中とは読まない")
for (edits, word) in [(["dataplane.state": "recovering"], "付け直している"), (["dataplane.state": "error", "dataplane.write_state": "error"], "書き込みが失敗し続けている"),
                      (["dataplane.state": "ok", "dataplane.write_state": "error"], "書き込みが失敗し続けている"), (["dataplane.state": "error"], "止まっている"),
                      (["dataplane.state": "failed"], "止まっている"), (["dataplane.state": "newstate"], "止まっている")] as [([String: Any?], String)] {
    let ev = evaluate(sample(edits), now: at(1))
    check(ev.health == .noLink && ev.headline == "接続中だが通信できない" && ev.detail.contains(word), "鍵はあるがデータ面が \(edits) → noLink", "\(ev)")
}
check(evaluate(sample(["dataplane": nil]), now: at(1)).health == .connected, "dataplane の項目が無い内容は、鍵世代だけで読む (主の status と同じ)")
do {
    let ev = evaluate(sample(["dataplane.read_error_count": 3, "dataplane.reattach_count": 2]), now: at(1))
    let dp = panelRows(ev).first { $0.label == "データ面" }?.value ?? ""
    check(dp == "ok (書き込み ok) / 読み取りの失敗 3・付け直し 2", "データ面の回数は 0 でないものだけ出す", dp)
}

// 新鮮な stopped / cleanup_failed。古くなっても「その時点で止まった」記録として stopped のまま
do {
    let stopped = sample(["state": "stopped", "established": false])
    let ev = evaluate(stopped, now: at(2))
    check(ev.health == .stopped && ev.headline == "停止" && ev.detail.contains("2 秒 前"), "新鮮な stopped → stopped", "\(ev)")
    let old = evaluate(stopped, now: at(3 * 3600 + 5 * 60))
    check(old.health == .stopped && old.detail.contains("3 時間 5 分 前"), "古い stopped → stopped のまま (止まった時点の記録。経過を出す)", "\(old)")
    check(evaluate(stopped, now: at(-60)).reason == .future(60), "stopped でも、先の時刻は確認できない")
    let cf = evaluate(sample(["state": "cleanup_failed", "established": false]), now: at(2))
    check(cf.health == .stopped && cf.headline.contains("片付けに失敗"), "cleanup_failed → stopped (片付けに失敗)", "\(cf)")
}

// 古い running: 確認できない (停止ではない)。最後に読めた内容は残す
do {
    let ev = evaluate(real, now: at(21))
    check(ev.health == .unknown && ev.reason == .stale(21) && ev.headline == "状態を確認できない", "古い running (21 秒) → unknown", "\(ev)")
    check(ev.detail.contains("止まっているとは限らない") && !ev.headline.contains("停止"), "古い running: 停止と断定しない文")
    check(ev.status?.version == "stage1-13" && panelRows(ev).contains { $0.label == "最後の更新" && $0.value == "21 秒 前" }, "古い running: 最後に読めた内容は参考として残る")
    check(evaluate(real, now: at(86400 * 3)).health == .unknown, "古い running (3 日) → unknown")
}
// 未来の時刻
do {
    let ev = evaluate(real, now: at(-6))
    check(ev.health == .unknown && ev.reason == .future(6) && ev.detail.contains("先"), "未来の時刻 (6 秒先) → unknown", "\(ev)")
    check(panelRows(ev).contains { $0.label == "最後の更新" && $0.value == "6 秒 先" }, "未来の時刻: パネルは「先」と出す")
    check(evaluate(real, now: at(-3600)).health == .unknown, "未来の時刻 (1 時間先) → unknown")
}
// 欠落・読めない
do {
    let ev = evaluate(.missing, now: at(0))
    check(ev.health == .unknown && ev.reason == .missing && ev.status == nil && panelRows(ev).isEmpty, "欠落 → unknown", "\(ev)")
    check(ev.detail.contains("止まっているとは限らない"), "欠落: 停止と断定しない文")
    let un = evaluate(.unreadable("Permission denied"), now: at(0))
    check(un.health == .unknown && un.reason == .unreadable("Permission denied") && un.detail.contains("Permission denied"), "読めない (権限) → unknown")
}
// 壊れた JSON
for (name, text) in [("空", ""), ("途中で切れた", String(realSample.prefix(120))), ("JSON でない", "not json at all"), ("配列", "[1,2,3]"), ("null", "null"),
                     ("schema が文字列", "{\"schema\":\"1\",\"state\":\"running\",\"updated_at\":\"2026-11-17T22:54:16+09:00\"}"), ("schema なし", "{\"state\":\"running\"}")] {
    let ev = evaluate(.data(Data(text.utf8)), now: at(1))
    check(ev.health == .unknown && ev.reason == .badJSON && ev.status == nil, "壊れた JSON (\(name)) → unknown", "\(ev)")
}
check(evaluate(sample(["state": nil]), now: at(1)).reason == .badJSON, "必須の項目 (state) が無い → unknown")
check(evaluate(sample(["updated_at": nil]), now: at(1)).reason == .badJSON, "必須の項目 (updated_at) が無い → unknown")
check(evaluate(sample(["pid": "abc"]), now: at(1)).reason == .badJSON, "項目の型が違う → unknown")
check(evaluate(sample(["updated_at": "yesterday"]), now: at(1)).reason == .badTime("yesterday"), "更新時刻を読めない → unknown")
// schema 不一致 (ほかの項目が正しくても・形が違っていても)
for v in [0, 2, 99] {
    let ev = evaluate(sample(["schema": v]), now: at(1))
    check(ev.health == .unknown && ev.reason == .schema(v) && ev.status == nil && ev.detail.contains("版 \(v)"), "schema \(v) → unknown", "\(ev)")
}
check(evaluate(.data(Data("{\"schema\":2,\"state\":7}".utf8)), now: at(1)).reason == .schema(2), "schema 不一致は、ほかの項目の形より先に判定する")
// 知らない state
check(evaluate(sample(["state": "paused"]), now: at(1)).reason == .state("paused"), "知らない state → unknown")
// 知らない項目が増えていても読める (項目を足すだけなら schema は上がらない)
check(evaluate(sample(["new_field": ["a": 1], "dataplane.extra": true]), now: at(1)).health == .connected, "知らない項目は読み飛ばす")

// ---------------------------------------------------------------- 長さの表示

for (sec, want) in [(0.0, "0 秒"), (59.9, "59 秒"), (60, "1 分 0 秒"), (3599, "59 分 59 秒"), (3600, "1 時間 0 分"), (86399, "23 時間 59 分"), (86400 * 2 + 3600 * 5, "2 日 5 時間"), (-4, "0 秒")] {
    check(formatDuration(sec) == want, "長さ \(sec) 秒 → \(want)", formatDuration(sec))
}

for (sec, want) in [(Double.greatestFiniteMagnitude, "106751991167300 日 15 時間"), (9.3e18, "106751991167300 日 15 時間"), (9223372036854775808.0, "106751991167300 日 15 時間"),
                    (-Double.greatestFiniteMagnitude, "0 秒"), (Double.infinity, "?"), (-Double.infinity, "?"), (Double.nan, "?"), (9.0e18, "104166666666666 日 16 時間")] {
    check(formatDuration(sec) == want, "長さ (範囲の端) \(sec) 秒 → \(want)", formatDuration(sec))
}
check(formatDuration(seconds: Int64.max) == "106751991167300 日 15 時間" && formatDuration(seconds: Int64.min) == "0 秒" && formatDuration(seconds: 71) == "1 分 11 秒", "長さ: 整数のまま整形する")

// ---------------------------------------------------------------- ログイン項目の状態の表し方

check(LoginItemState.enabled.registered && LoginItemState.requiresApproval.registered && !LoginItemState.notRegistered.registered
      && !LoginItemState.notFound.registered && !LoginItemState.unknown.registered, "ログイン項目: 承認待ちは登録済みとして扱う (登録を外せる)")
check(LoginItemState.requiresApproval.needsApproval && !LoginItemState.enabled.needsApproval && !LoginItemState.notRegistered.needsApproval, "ログイン項目: 許可が要るのは承認待ちだけ")
check(LoginItemState.enabled.text.contains("登録済み") && LoginItemState.enabled.text.contains("許可あり") && LoginItemState.requiresApproval.text.contains("登録済み")
      && LoginItemState.requiresApproval.text.contains("承認待ち") && LoginItemState.requiresApproval.text.contains("登録を外す"), "ログイン項目: 登録の有無と許可を分けて書く")
check(LoginItemState.notFound.text.contains("原因は特定できない") && !LoginItemState.notFound.text.contains("/Applications に置いてから"), "ログイン項目: 見つからない原因を断定しない")
check(loginItemNote(.notRegistered, note: "") == "未登録" && loginItemNote(.notRegistered, note: "登録を外した") == "登録を外した — 今の状態: 未登録", "ログイン項目: 補足の行")

// ---------------------------------------------------------------- ファイルの読み取り

let tmp = FileManager.default.temporaryDirectory.appendingPathComponent("lovyanvpn-app-test-\(ProcessInfo.processInfo.processIdentifier)")
try! FileManager.default.createDirectory(at: tmp, withIntermediateDirectories: true)
defer { try? FileManager.default.removeItem(at: tmp) }
do {
    let f = tmp.appendingPathComponent("status.json").path
    check(readStatusSource(path: f) == .missing, "読み取り: 無いファイル → missing")
    check(readStatusSource(path: tmp.appendingPathComponent("none/status.json").path) == .missing, "読み取り: 無いディレクトリ → missing")
    FileManager.default.createFile(atPath: f, contents: Data(realSample.utf8))
    check(readStatusSource(path: f) == real && evaluate(readStatusSource(path: f), now: at(1)).health == .connected, "読み取り: 在るファイル → 中身")
    chmod(f, 0)
    if case .unreadable = readStatusSource(path: f) { check(true, "読み取り: 権限が無い → unreadable") } else { check(geteuid() == 0, "読み取り: 権限が無い → unreadable") }
    chmod(f, 0o644)
    if case .unreadable = readStatusSource(path: tmp.path) { check(true, "読み取り: ディレクトリ → unreadable") } else { check(false, "読み取り: ディレクトリ → unreadable") }
}

// ---------------------------------------------------------------- lovyanvpnctl の実行 (代役)

check(shellQuote("a b") == "'a b'" && shellQuote("it's") == "'it'\\''s'", "シェルの引用")
check(appleScriptString("a\"b\\c") == "\"a\\\"b\\\\c\"", "AppleScript の文字列")
do {
    let s = ctlAppleScript(path: "/usr/local/lovyanvpn/bin/lovyanvpnctl", args: ["stop"], admin: true, prompt: "確認")
    check(s == "do shell script \"'/usr/local/lovyanvpn/bin/lovyanvpnctl' 'stop' 2>&1\" with prompt \"確認\" with administrator privileges without altering line endings", "管理者の確認つきの AppleScript", s)
    check(!ctlAppleScript(path: "/x", args: ["log", "200"], admin: false, prompt: "").contains("administrator"), "試験用の AppleScript は管理者の確認を含まない")
}
do {
    let e = parseOSAError("0:55: execution error: lovyanvpnctl: 有効にできない (1)\n")
    check(e.message == "lovyanvpnctl: 有効にできない" && e.code == 1, "osascript の失敗の読み取り", "\(e)")
    check(parseOSAError("0:107: execution error: User canceled. (-128)").code == -128, "osascript の取り消しの読み取り")
    check(parseOSAError("").message == "" && parseOSAError("something else").code == nil, "osascript の失敗: 形が違う出力")
}

// 代役の lovyanvpnctl: 受け取った引数を記録し、引数に応じて成功・失敗する。名前に空白と引用符を含む場所に置く (引用の確認)
let ctlDir = tmp.appendingPathComponent("dir with 'quote' \"dq\"")
try! FileManager.default.createDirectory(at: ctlDir, withIntermediateDirectories: true)
let fakeCtl = ctlDir.appendingPathComponent("lovyanvpnctl").path
let callLog = tmp.appendingPathComponent("calls.log").path
let fake = """
#!/bin/bash
echo "uid=$(id -u) args=$*" >> \(shellQuote(callLog))
case "$1" in
  start) echo "始めた。状態は sudo lovyanvpnctl status (接続まで数秒かかる)"; exit 0 ;;
  stop)  echo "lovyanvpnctl: サービスが止まらない (launchctl print で状態を見る)" >&2; exit 1 ;;
  restart) echo "out line"; echo "err line" >&2; exit 0 ;;
  set-endpoints) [ $# = 2 ] || { echo "lovyanvpnctl: 使い方 (値は 1 つ)" >&2; exit 2; }; echo "設定を書き換えた: etc/config.json"; echo "まだ反映されていない: 反映は再起動後"; exit 0 ;;
  set-listen) echo "set-listen: この設定の役割は initiator。待ち受けのポートを持つのは responder だけ (何も変えていない)" >&2; exit 1 ;;
  log) i=1; while [ $i -le "$2" ]; do echo "2026-11-17 22:00:00.000 line $i"; i=$((i + 1)); done; exit 0 ;;
esac
echo "lovyanvpnctl: 使い方" >&2; exit 2
"""
FileManager.default.createFile(atPath: fakeCtl, contents: Data(fake.utf8))
chmod(fakeCtl, 0o755)
func calls() -> [String] { ((try? String(contentsOfFile: callLog, encoding: .utf8)) ?? "").split(separator: "\n").map(String.init) }

for mode in [CtlMode.direct, CtlMode.script] {
    try? FileManager.default.removeItem(atPath: callLog)
    let r = CtlRunner(path: fakeCtl, mode: mode)
    let s = r.run(.start)
    check(s.ok && !s.cancelled && s.output.contains("始めた"), "[\(mode)] 開始: 成功と出力", "\(s)")
    let p = r.run(.stop)
    check(!p.ok && !p.cancelled && p.output.contains("サービスが止まらない"), "[\(mode)] 停止の失敗: 理由 (標準エラー) が結果に入る", "\(p)")
    let rs = r.run(.restart)
    check(rs.ok && rs.output.contains("out line") && rs.output.contains("err line"), "[\(mode)] 再起動: 標準出力と標準エラーの両方", "\(rs)")
    let lg = r.log(lines: 200)
    let lines = lg.output.split(separator: "\n")
    check(lg.ok && lines.count == 200 && lines.last == "2026-11-17 22:00:00.000 line 200", "[\(mode)] 記録の末尾 200 行", "行数 \(lines.count)")
    let me = getuid()
    check(calls() == ["uid=\(me) args=start", "uid=\(me) args=stop", "uid=\(me) args=restart", "uid=\(me) args=log 200"], "[\(mode)] 代役が受け取った引数 (固定の語だけ。root ではない)", "\(calls())")
    let none = CtlRunner(path: tmp.appendingPathComponent("none").path, mode: mode).run(.start)
    check(!none.ok && !none.cancelled && !none.output.isEmpty, "[\(mode)] lovyanvpnctl が無い: 失敗と理由", "\(none)")
}
// 管理者の確認を挟む経路は、検査に通らないファイルを実行しない (確認のダイアログも出さない)
do {
    try? FileManager.default.removeItem(atPath: callLog)
    let r = CtlRunner(path: fakeCtl, mode: .admin).run(.start)
    check(!r.ok && !r.cancelled && r.output.hasPrefix("実行しない: ") && calls().isEmpty, "[admin] 検査に通らない lovyanvpnctl は実行しない", "\(r) \(calls())")
    let lg = CtlRunner(path: fakeCtl, mode: .admin).log(lines: 200)
    check(!lg.ok && lg.output.hasPrefix("実行しない: ") && calls().isEmpty, "[admin] 記録の読み取りも、同じ検査を通らなければ実行しない", "\(lg)")
    let none = CtlRunner(path: tmp.appendingPathComponent("none").path, mode: .admin).run(.stop)
    check(!none.ok && none.output.hasPrefix("実行しない: "), "[admin] lovyanvpnctl が無い: 実行しない", "\(none)")
}

// ---------------------------------------------------------------- root で実行する前の検査 (判定の部分。調べた内容は代役)
//
// root 所有の配置は試験で作れないので、「調べた内容」を代役で与えて判定を確かめる。実際のファイルシステムで読む部分は、下の節。

let dirMode = mode_t(S_IFDIR | 0o755), fileMode = mode_t(S_IFREG | 0o755), linkMode = mode_t(S_IFLNK | 0o755)
func facts(_ mode: mode_t, uid: uid_t = 0, acl: ACLRead = .kinds([])) -> PathInspection { .found(PathFacts(mode: mode, uid: uid, acl: acl)) }
let ctlPath = "/usr/local/lovyanvpn/bin/lovyanvpnctl"
let goodTree: [String: PathInspection] = ["/": facts(dirMode), "/usr": facts(dirMode), "/usr/local": facts(dirMode), "/usr/local/lovyanvpn": facts(dirMode),
                                          "/usr/local/lovyanvpn/bin": facts(dirMode), ctlPath: facts(fileMode)]
/// goodTree の一部を書き換えた配置で検査する。調べた要素を seen に記録する。
var seen: [String] = []
func verdict(_ edits: [String: PathInspection] = [:], path: String = ctlPath, alsoOwner: uid_t? = nil) -> String? {
    var tree = goodTree
    for (k, v) in edits { tree[k] = v }
    seen = []
    return checkRootOwnedExecutable(path, alsoOwner: alsoOwner) { p in
        seen.append(p)
        return tree[p] ?? .missing
    }
}
check(verdict() == nil, "検査: 全要素が root・755・ACL なし → 通す", "\(String(describing: verdict()))")
check(seen == ["/", "/usr", "/usr/local", "/usr/local/lovyanvpn", "/usr/local/lovyanvpn/bin", ctlPath], "検査: / から最終ファイルまでの全要素を、上から順に調べる", "\(seen)")
check(verdict([ctlPath: facts(mode_t(S_IFREG | 0o555))]) == nil && verdict(["/usr": facts(mode_t(S_IFDIR | 0o700))]) == nil, "検査: より狭い権限は通す")
// 途中の symlink (レビューの再現の形: 親が symlink)
for p in ["/usr", "/usr/local", "/usr/local/lovyanvpn", "/usr/local/lovyanvpn/bin"] {
    let v = verdict([p: facts(linkMode)])
    check(v != nil && v!.contains("\(p) が symlink"), "検査: 途中の \(p) が symlink → 拒否", "\(String(describing: v))")
    check(seen.last == p, "検査: symlink の先は調べない (\(p) で止まる)", "\(seen)")
}
check(verdict([ctlPath: facts(linkMode)])?.contains("symlink") == true, "検査: 最終ファイルが symlink → 拒否")
// 所有者
for p in ["/", "/usr", "/usr/local", "/usr/local/lovyanvpn", "/usr/local/lovyanvpn/bin", ctlPath] {
    let dir = p != ctlPath
    let v = verdict([p: facts(dir ? dirMode : fileMode, uid: 501)])
    check(v != nil && v!.contains("\(p) の所有者が root でない (uid 501)"), "検査: \(p) の所有者が管理者でない → 拒否", "\(String(describing: v))")
    // グループ・他人が書ける
    for bits in [0o775, 0o757, 0o777] as [mode_t] {
        let w = verdict([p: facts((dir ? mode_t(S_IFDIR) : mode_t(S_IFREG)) | bits)])
        check(w != nil && w!.contains("\(p) を、グループか他人が書ける"), "検査: \(p) の権限 \(String(bits, radix: 8)) → 拒否", "\(String(describing: w))")
    }
    // 書き込みを許す ACL (親と、実行ファイル自身)
    let a = verdict([p: facts(dir ? dirMode : fileMode, acl: .kinds([1]))])
    check(a != nil && a!.contains("\(p) の ACL の 0 番目の項目が権限を与えている"), "検査: \(p) に権限を与える ACL → 拒否", "\(String(describing: a))")
    let mixed = verdict([p: facts(dir ? dirMode : fileMode, acl: .kinds([2, 2, 1]))])
    check(mixed != nil && mixed!.contains("ACL の 2 番目"), "検査: \(p) の ACL に deny と許可が混ざる → 拒否", "\(String(describing: mixed))")
    for kind in [0, 3, 4, 15] as [UInt32] {
        check(verdict([p: facts(dir ? dirMode : fileMode, acl: .kinds([kind]))]) != nil, "検査: \(p) の ACL の種類 \(kind) (deny 以外) → 拒否")
    }
    check(verdict([p: facts(dir ? dirMode : fileMode, acl: .kinds([2, 2]))]) == nil, "検査: \(p) の ACL が deny だけ → 通す (誰の権限も増やさない)")
    let unread = verdict([p: facts(dir ? dirMode : fileMode, acl: .failed("Operation not permitted"))])
    check(unread != nil && unread!.contains("\(p) の ACL を調べられない"), "検査: \(p) の ACL を読めない → 拒否", "\(String(describing: unread))")
    let err = verdict([p: .failed("Permission denied")])
    check(err != nil && err!.contains("\(p) を調べられない"), "検査: \(p) を調べられない → 拒否", "\(String(describing: err))")
    let gone = verdict([p: .missing])
    check(gone != nil && gone!.contains("\(p) が無い") && gone!.contains("導入されていない"), "検査: \(p) が無い → 拒否 (導入されていない)", "\(String(describing: gone))")
}
// 種類
check(verdict(["/usr/local": facts(fileMode)])?.contains("/usr/local がディレクトリでない") == true, "検査: 途中が通常ファイル → 拒否")
check(verdict([ctlPath: facts(dirMode)])?.contains("通常ファイルでない") == true, "検査: 最終がディレクトリ → 拒否")
check(verdict([ctlPath: facts(mode_t(S_IFIFO | 0o755))])?.contains("通常ファイルでない") == true && verdict(["/usr": facts(mode_t(S_IFCHR | 0o755))])?.contains("ディレクトリでない") == true, "検査: FIFO・デバイス → 拒否")
check(verdict([ctlPath: facts(mode_t(S_IFREG | 0o644))])?.contains("実行できない") == true, "検査: 実行できない → 拒否")
// 経路の書き方
for bad in ["", "/", "usr/local/lovyanvpn/bin/lovyanvpnctl", "/usr/local/../local/lovyanvpn/bin/lovyanvpnctl", "/usr/./local/lovyanvpn/bin/lovyanvpnctl", "/usr//local/lovyanvpn/bin/lovyanvpnctl",
            "/usr/local/lovyanvpn/bin/lovyanvpnctl/", "/usr/local/lovyanvpn/bin/..", "/usr/local/lovyanvpn/bin/lovyanvpnctl\0x"] {
    let v = verdict(path: bad)
    check(v != nil && v!.contains("絶対パス") && seen.isEmpty, "検査: 経路の書き方 \"\(bad.replacingOccurrences(of: "\0", with: "\\0"))\" → 調べずに拒否", "\(String(describing: v)) \(seen)")
}
// 所有者の代役 (試験用) は、既定では付かない
check(verdict([ctlPath: facts(fileMode, uid: 501)], alsoOwner: 501) == nil && verdict([ctlPath: facts(fileMode, uid: 502)], alsoOwner: 501) != nil, "検査: 所有者の代役は、指定した uid だけを足す")
// 検査を通らなければ、管理者の確認 (osascript) へ進まない: CtlRunner は検査の結果だけで戻る (上の [admin] の試験)

// ACL の読み取り結果の形
do {
    /// getattrlist の結果の形を作る。kinds が nil なら「ACL なし」(長さ 0)。
    func filesec(_ kinds: [UInt32]?, count: UInt32? = nil, magic: UInt32 = 0x012c_c16d) -> [UInt8] {
        func le(_ v: UInt32) -> [UInt8] { [UInt8(v & 0xff), UInt8(v >> 8 & 0xff), UInt8(v >> 16 & 0xff), UInt8(v >> 24 & 0xff)] }
        guard let kinds = kinds else { return le(12) + le(8) + le(0) }
        var sec = le(magic) + [UInt8](repeating: 0, count: 32) + le(count ?? UInt32(kinds.count)) + le(0)
        for k in kinds { sec += [UInt8](repeating: 0xab, count: 16) + le(k | 0x20) + le(0xffff_ffff) } // 種類は下位 4 ビット (上位は継承などのフラグ)
        return le(UInt32(12 + sec.count)) + le(8) + le(UInt32(sec.count)) + sec
    }
    check(parseFilesec(filesec(nil)) == [] && parseFilesec(filesec([])) == [] && parseFilesec(filesec([], count: 0xffff_ffff)) == [], "ACL の形: ACL なし (長さ 0・項目 0・NOACL)")
    check(parseFilesec(filesec([1])) == [1] && parseFilesec(filesec([2, 1, 2])) == [2, 1, 2], "ACL の形: 項目の種類を順に読む")
    check(parseFilesec(filesec([1]) + [UInt8](repeating: 0, count: 100)) == [1], "ACL の形: 後ろの余り (バッファの残り) は見ない")
    check(parseFilesec([]) == nil && parseFilesec([12, 0, 0, 0]) == nil && parseFilesec(filesec([1], magic: 0)) == nil && parseFilesec(filesec([1], count: 2)) == nil
          && parseFilesec(filesec([], count: 129)) == nil && parseFilesec(Array(filesec([1, 1]).dropLast(8))) == nil && parseFilesec([UInt8](repeating: 0xff, count: 64)) == nil
          && parseFilesec([UInt8](repeating: 0, count: 64)) == nil, "ACL の形: 読み取れない形は、ACL なしと読まない")
}

// ---------------------------------------------------------------- root で実行する前の検査 (実際のファイルシステムで読む部分)
//
// 一時ディレクトリに実物を置いて、lstat と getattrlist で読むところまでを通す。一時ディレクトリより上の要素は、機体ごとに
// 違う (利用者の所有・/tmp は誰でも書ける) ので「root の 755」と答える代役にし、下の要素だけを実際に調べる。
// 所有者は root にできないので、通す側の対照では、自分の uid を所有者の代役として足す。
do {
    let base = String(cString: realpath(tmp.path, nil))
    let me = getuid()
    func hybrid(_ p: String) -> PathInspection { (p == base || base.hasPrefix(p == "/" ? "/" : p + "/")) ? facts(dirMode) : inspectPath(p) }
    func chmodTool(_ args: String...) -> Bool {
        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/bin/chmod")
        p.arguments = args
        p.standardOutput = FileHandle.nullDevice
        p.standardError = FileHandle.nullDevice
        do { try p.run() } catch { return false }
        p.waitUntilExit()
        return p.terminationStatus == 0
    }
    let realDir = base + "/real", realCtl = realDir + "/lovyanvpnctl"
    mkdir(realDir, 0o755)
    FileManager.default.createFile(atPath: realCtl, contents: Data("#!/bin/sh\nexit 0\n".utf8))
    chmod(realDir, 0o755)
    chmod(realCtl, 0o755)
    check(inspectPath(realCtl) == .found(PathFacts(mode: mode_t(S_IFREG | 0o755), uid: me, acl: .kinds([]))) && inspectPath(base + "/absent") == .missing, "実物: 調べた内容 (種類・権限・所有者・ACL なし) と、無いもの", "\(inspectPath(realCtl))")
    check(checkRootOwnedExecutable(realCtl, alsoOwner: me, inspect: hybrid) == nil, "実物: 対照 (実物のディレクトリと 755 のファイル) は通る", "\(String(describing: checkRootOwnedExecutable(realCtl, alsoOwner: me, inspect: hybrid)))")
    // 非管理者が所有する親・ファイル (所有者の代役なし = 製品と同じ基準)
    let own = checkRootOwnedExecutable(realCtl, inspect: hybrid)
    check(own != nil && own!.contains("\(realDir) の所有者が root でない (uid \(me))"), "実物: 非管理者が所有する親 → 拒否", "\(String(describing: own))")
    // 途中の symlink
    symlink(realDir, base + "/linkdir")
    let viaLink = checkRootOwnedExecutable(base + "/linkdir/lovyanvpnctl", alsoOwner: me, inspect: hybrid)
    check(viaLink != nil && viaLink!.contains("\(base)/linkdir が symlink"), "実物: 途中の symlink (実物を指していても) → 拒否", "\(String(describing: viaLink))")
    // レビューの再現: 利用者の一時ディレクトリの parent -> /bin を通した parent/ls (最終の ls は root の 755)
    symlink("/bin", base + "/parent")
    let repro = checkRootOwnedExecutable(base + "/parent/ls", inspect: hybrid)
    check(repro != nil && repro!.contains("\(base)/parent が symlink"), "実物: レビューの再現 (parent -> /bin の parent/ls) → 拒否", "\(String(describing: repro))")
    check(checkRootOwnedExecutable(base + "/parent/ls") != nil && checkRootOwnedExecutable(tmp.path + "/parent/ls") != nil, "実物: 同じ再現を、代役なし (製品と同じ呼び出し) でも拒否")
    symlink(realCtl, base + "/linkfile")
    check(checkRootOwnedExecutable(base + "/linkfile", alsoOwner: me, inspect: hybrid)?.contains("symlink") == true, "実物: 最終ファイルが symlink → 拒否")
    // グループ・他人が書ける親・ファイル
    chmod(realDir, 0o775)
    check(checkRootOwnedExecutable(realCtl, alsoOwner: me, inspect: hybrid)?.contains("\(realDir) を、グループか他人が書ける") == true, "実物: グループが書ける親 → 拒否")
    chmod(realDir, 0o757)
    check(checkRootOwnedExecutable(realCtl, alsoOwner: me, inspect: hybrid)?.contains("\(realDir) を、グループか他人が書ける") == true, "実物: 他人が書ける親 → 拒否")
    chmod(realDir, 0o755)
    chmod(realCtl, 0o775)
    check(checkRootOwnedExecutable(realCtl, alsoOwner: me, inspect: hybrid)?.contains("\(realCtl) を、グループか他人が書ける") == true, "実物: グループが書けるファイル → 拒否")
    chmod(realCtl, 0o755)
    // 書き込みを許す ACL (親と、実行ファイル自身)。権限 (mode) は 755 のまま
    for (target, name) in [(realDir, "親"), (realCtl, "実行ファイル")] {
        let grant = target == realDir ? "everyone allow add_file,delete_child" : "everyone allow write"
        check(chmodTool("+a", grant, target), "実物: \(name)に、書き込みを許す ACL を付ける (準備)")
        check(readACLKinds(target) == .kinds([1]), "実物: \(name)の ACL を読む (許可が 1 つ)", "\(readACLKinds(target))")
        var st = stat()
        lstat(target, &st)
        check(st.st_mode & 0o022 == 0, "実物: \(name)の権限 (mode) は 755 のまま")
        let v = checkRootOwnedExecutable(realCtl, alsoOwner: me, inspect: hybrid)
        check(v != nil && v!.contains("\(target) の ACL の 0 番目の項目が権限を与えている"), "実物: \(name)に書き込みを許す ACL → 拒否", "\(String(describing: v))")
        check(chmodTool("-N", target) && readACLKinds(target) == .kinds([]), "実物: \(name)の ACL を取り除くと、ACL なしに戻る")
        check(checkRootOwnedExecutable(realCtl, alsoOwner: me, inspect: hybrid) == nil, "実物: \(name)の ACL を取り除くと通る")
        // deny だけの ACL は通す
        check(chmodTool("+a", "everyone deny delete", target) && readACLKinds(target) == .kinds([2]), "実物: \(name)に deny の ACL を付ける (準備)", "\(readACLKinds(target))")
        check(checkRootOwnedExecutable(realCtl, alsoOwner: me, inspect: hybrid) == nil, "実物: \(name)の ACL が deny だけ → 通す")
        check(chmodTool("+a", grant, target) && checkRootOwnedExecutable(realCtl, alsoOwner: me, inspect: hybrid) != nil, "実物: \(name)の ACL に deny と許可が混ざる → 拒否")
        _ = chmodTool("-N", target)
    }
    // symlink 自体の ACL を読む (たどらない)
    check(readACLKinds(base + "/parent") == .kinds([]), "実物: symlink はたどらずに、その ACL を読む", "\(readACLKinds(base + "/parent"))")
    if case .failed = readACLKinds(base + "/absent") { check(true, "実物: 無いものの ACL は読めない (ACL なしと読まない)") } else { check(false, "実物: 無いものの ACL は読めない (ACL なしと読まない)") }
    // 実行できないファイル・ディレクトリ
    chmod(realCtl, 0o644)
    check(checkRootOwnedExecutable(realCtl, alsoOwner: me, inspect: hybrid)?.contains("実行できない") == true, "実物: 実行できないファイル → 拒否")
    chmod(realCtl, 0o755)
    check(checkRootOwnedExecutable(realDir, alsoOwner: me, inspect: hybrid)?.contains("通常ファイルでない") == true, "実物: ディレクトリ → 拒否")
    check(checkRootOwnedExecutable(base + "/absent/lovyanvpnctl", alsoOwner: me, inspect: hybrid)?.contains("導入されていない") == true, "実物: 途中が無い → 拒否 (導入されていない)")
    // この機体の実際の配置 (システムの /bin/ls)。機体に依る確認は、ここだけ
    check(checkRootOwnedExecutable("/bin/ls") == nil && checkRootOwnedExecutable("/etc") != nil && checkRootOwnedExecutable("/etc/hosts") != nil && checkRootOwnedExecutable("/tmp/ls") != nil,
          "実機: /bin/ls は通る。/etc (symlink)・/etc/hosts・/tmp/ls は通らない", "\(String(describing: checkRootOwnedExecutable("/bin/ls")))")
}
check(CtlAction.allCases.map { $0.rawValue } == ["start", "stop", "restart"], "操作は start / stop / restart だけ")

// ---------------------------------------------------------------- 設定の表示 (公開用の状態ファイルの endpoints / listen)

/// 実機 (stage1-14) の initiator が書く形: realSample の役割を変え、接続先の一覧を足したもの。
func initiator(_ edits: [String: Any?] = [:]) -> StatusSource {
    var e: [String: Any?] = ["role": "initiator", "version": "stage1-14", "endpoints": ["vpn.example.net:47800", "192.0.2.10:47800"]]
    for (k, v) in edits { e[k] = v }
    return sample(e)
}
func rowsText(_ info: SettingsInfo) -> String { settingsRows(info).map { "\($0.label)=\($0.value)" }.joined(separator: "\n") }
do {
    // initiator: 接続先の一覧
    let ev = evaluate(initiator(), now: at(1))
    let info = settingsInfo(ev)
    check(ev.health == .connected && info.content == .endpoints(["vpn.example.net:47800", "192.0.2.10:47800"]) && info.editable == .endpoints && info.note.isEmpty,
          "設定: initiator の接続先を読む", "\(info)")
    check(rowsText(info) == "接続先 1=vpn.example.net:47800\n接続先 2=192.0.2.10:47800", "設定: 接続先の表示 (設定の順のまま)", rowsText(info))
    check(panelRows(ev).map { $0.label } == ["役割", "相手", "鍵世代", "データ面", "最後の更新", "版"], "設定の項目が在っても、従来のパネルの項目は変わらない")
    // responder: 待ち受け
    let rv = evaluate(sample(["listen": ":47800"]), now: at(1))
    let rinfo = settingsInfo(rv)
    check(rinfo.content == .listen(raw: ":47800", port: 47800) && rinfo.editable == .listen && rinfo.note.isEmpty, "設定: responder の待ち受けを読む", "\(rinfo)")
    check(rowsText(rinfo) == "待ち受けポート=47800", "設定: 待ち受けポートの表示", rowsText(rinfo))
    let bound = settingsInfo(evaluate(sample(["listen": "192.0.2.1:47801"]), now: at(1)))
    check(bound.content == .listen(raw: "192.0.2.1:47801", port: 47801) && rowsText(bound) == "待ち受けポート=47801 (設定は 192.0.2.1:47801。アドレスの部分は変えない)",
          "設定: 束縛するアドレスつきの待ち受け (ポートを取り出し、設定の文字列も出す)", rowsText(bound))
    for raw in ["47800", ":0", ":65536", ":abc", ":", "host:047800", ":47800 "] {
        let i = settingsInfo(evaluate(sample(["listen": raw]), now: at(1)))
        check(i.content == .listen(raw: raw, port: nil) && rowsText(i).contains("として読めない") && i.editable == .listen, "設定: 読めない形の待ち受け \"\(raw)\" は、ポートを推測しない", "\(i)")
    }
    // 欠落 (古いデーモン): 状態の表示はそのまま、設定は「無い」と出す
    let oldEv = evaluate(real, now: at(1))
    let oldInfo = settingsInfo(oldEv)
    check(oldEv.health == .connected && oldInfo.content == .unavailable && oldInfo.editable == .listen && oldInfo.note.contains("listen") && oldInfo.note.contains("無い")
          && oldInfo.note.contains("古い可能性") && settingsRows(oldInfo).isEmpty, "設定: listen が無い (stage1-13 の実物) → 無いと出す (古い可能性)。状態は接続中のまま", "\(oldInfo)")
    let noEp = settingsInfo(evaluate(initiator(["endpoints": nil]), now: at(1)))
    check(noEp.content == .unavailable && noEp.editable == .endpoints && noEp.note.contains("endpoints") && noEp.note.contains("古い可能性"), "設定: endpoints が無い → 無いと出す (古い可能性)", "\(noEp)")
    let emptyEp = settingsInfo(evaluate(initiator(["endpoints": [String]()]), now: at(1)))
    check(emptyEp.content == .unavailable && emptyEp.editable == .endpoints && emptyEp.note.contains("1 件も設定されていない"), "設定: endpoints が空の一覧 → 値なしとして出す", "\(emptyEp)")
    check(settingsInfo(evaluate(sample(["listen": ""]), now: at(1))).content == .unavailable, "設定: listen が空文字 → 値なしとして出す")
    // 型違い: 設定の項目だけが読めない。状態の判定は変わらない
    for (name, bad) in [("文字列", "a:1" as Any), ("数値", 5), ("数値の一覧", [1, 2]), ("混ざった一覧", ["a:1", 2]), ("辞書", ["a": 1]), ("真偽", true), ("入れ子の一覧", [["a:1"]])] as [(String, Any)] {
        let e = evaluate(initiator(["endpoints": bad]), now: at(1))
        let i = settingsInfo(e)
        check(e.health == .connected && e.status?.endpoints == .invalid && i.content == .unavailable && i.editable == .endpoints && i.note.contains("読めない") && panelRows(e).count == 6,
              "設定: endpoints の型違い (\(name)) → 読めないと出す。状態は接続中のまま", "\(e.health) \(i)")
    }
    for (name, bad) in [("数値", 47800 as Any), ("一覧", [":47800"]), ("辞書", ["port": 47800]), ("真偽", false)] as [(String, Any)] {
        let e = evaluate(sample(["listen": bad]), now: at(1))
        let i = settingsInfo(e)
        check(e.health == .connected && e.status?.listen == .invalid && i.content == .unavailable && i.editable == .listen && i.note.contains("読めない"),
              "設定: listen の型違い (\(name)) → 読めないと出す。状態は接続中のまま", "\(e.health) \(i)")
    }
    check(settingsInfo(evaluate(initiator(["endpoints": NSNull()]), now: at(1))).content == .unavailable && evaluate(initiator(["endpoints": NSNull()]), now: at(1)).health == .connected, "設定: endpoints が null → 無いものとして出す")
    // 役割に合わない側の項目は使わない
    check(settingsInfo(evaluate(sample(["endpoints": ["a.example:1"]]), now: at(1))).content == .unavailable, "設定: responder に endpoints だけが在っても、接続先として出さない")
    check(settingsInfo(evaluate(initiator(["endpoints": nil, "listen": ":47800"]), now: at(1))).content == .unavailable, "設定: initiator に listen だけが在っても、待ち受けとして出さない")
    // 役割が分からない・ファイルを読めない
    for role in ["hub" as Any?, nil] {
        let i = settingsInfo(evaluate(initiator(["role": role]), now: at(1)))
        check(i.content == .unavailable && i.editable == nil && i.note.contains("役割"), "設定: 役割が \(role ?? "無い") → 表示も編集もできない", "\(i)")
    }
    for src in [StatusSource.missing, .unreadable("Permission denied"), .data(Data("{".utf8)), sample(["schema": 2])] {
        let i = settingsInfo(evaluate(src, now: at(1)))
        check(i.content == .unavailable && i.editable == nil && i.note.contains("読めていない") && settingsRows(i).isEmpty, "設定: 状態ファイルを読めない (\(src == .missing ? "欠落" : "ほか")) → 表示も編集もできない")
    }
    // 古い・停止の内容でも、最後に読めた設定は出す (断り書きは画面が添える)
    check(settingsInfo(evaluate(initiator(), now: at(600))).content == .endpoints(["vpn.example.net:47800", "192.0.2.10:47800"]), "設定: 古い running でも、最後に読めた接続先は出す")
    check(settingsInfo(evaluate(sample(["state": "stopped", "established": false, "listen": ":47800"]), now: at(600))).content == .listen(raw: ":47800", port: 47800), "設定: 停止の記録でも、待ち受けは出す")
    // 上限を超える一覧は、上限までを出して残りの件数を出す
    let many = settingsInfo(evaluate(initiator(["endpoints": (1...20).map { "h\($0).example:47800" }]), now: at(1)))
    check(settingsRows(many).count == maxEndpoints + 1 && settingsRows(many).last?.value.contains("あと 4 件") == true, "設定: 17 件以上の一覧は 16 件までを出し、残りの件数を出す", rowsText(many))
    // 鍵・トンネルのアドレス・インターフェース名に当たる項目が増えていても、設定の欄には出ない
    let extra = settingsInfo(evaluate(initiator(["psk": "secret", "tunnel_addr": "10.99.0.1", "ifname": "feth0", "private_key": "k"]), now: at(1)))
    check(!rowsText(extra).contains("secret") && !rowsText(extra).contains("10.99") && !rowsText(extra).contains("feth") && settingsRows(extra).count == 2, "設定: 出すのは接続先 (または待ち受け) だけ")
}

// ---------------------------------------------------------------- 設定の検査 (アプリ側)

func rows(_ list: [(String, String)]) -> [EndpointRow] { list.map { EndpointRow(host: $0.0, port: $0.1) } }
func reasons<T>(_ r: Result<T, SettingsRejection>) -> [String] { if case .failure(let e) = r { return e.reasons } else { return [] } }
func passes<T>(_ r: Result<T, SettingsRejection>) -> Bool { if case .success = r { return true } else { return false } }
do {
    // ポート
    for (s, want) in [("1", 1), ("47800", 47800), ("65535", 65535), ("80", 80)] { check(parsePortStrict(s) == want, "ポート \"\(s)\" → \(want)") }
    for s in ["", "0", "65536", "99999", "100000", "047800", "00", "+1", "-1", " 1", "1 ", "1.0", "1e3", "0x10", "４７８００", "47800\n", "abc", "4 7"] {
        check(parsePortStrict(s) == nil, "ポート \"\(s.replacingOccurrences(of: "\n", with: "\\n"))\" は受けない")
    }
    // 1 件ずつ: 通るもの
    for (h, p) in [("vpn.example.net", "47800"), ("192.0.2.10", "47800"), ("0.0.0.0", "1"), ("255.255.255.255", "65535"), ("localhost", "80"), ("a", "1"), ("A-b.Example.NET", "443"),
                   ("xn--eckwd4c7c.example", "47800"), ("1a.example", "1"), ("1.2.3.a4", "1"), (String(repeating: "a", count: 63) + ".example", "1")] {
        let r = validateEndpoints(rows([(h, p)]))
        check(passes(r), "接続先 \(h.prefix(24)):\(p) は通る", "\(reasons(r))")
    }
    // 1 件ずつ: 弾くもの (理由に含まれる語)
    let longName = Array(repeating: String(repeating: "a", count: 63), count: 4).joined(separator: ".") // 255 文字
    for (h, p, word) in [("", "47800", "ホストが空"), ("vpn.example.net", "", "ポートが空"), ("", "", "ホストが空"),
                         ("vpn.example.net", "0", "1〜65535"), ("vpn.example.net", "65536", "1〜65535"), ("vpn.example.net", "047800", "1〜65535"), ("vpn.example.net", "-1", "1〜65535"),
                         ("vpn.example.net", "４７８００", "1〜65535"), ("vpn.example.net", "abc", "1〜65535"),
                         (" vpn.example.net", "47800", "空白"), ("vpn.example.net ", "47800", "空白"), ("vpn.example.net", " 47800", "空白"), ("vpn example.net", "47800", "空白"),
                         ("vpn.example.net\n", "47800", "空白"), ("vpn.example.net\u{3000}", "47800", "空白"), ("vpn.example.net\t", "47800", "空白"),
                         ("::1", "47800", "IPv6"), ("[::1]", "47800", "IPv6"), ("2001:db8::1", "47800", "IPv6"), ("vpn.example.net:47800", "47800", "ポートはポートの欄"),
                         ("256.1.1.1", "47800", "正しい形でない"), ("1.2.3", "47800", "正しい形でない"), ("01.2.3.4", "47800", "正しい形でない"), ("1.2.3.4.5", "47800", "正しい形でない"),
                         ("1.2.3.4.", "47800", "正しい形でない"), ("vpn.example.net.", "47800", "正しい形でない"), (".example.net", "47800", "正しい形でない"), ("a..b", "47800", "正しい形でない"),
                         ("-a.example", "47800", "正しい形でない"), ("a-.example", "47800", "正しい形でない"), (String(repeating: "a", count: 64) + ".example", "47800", "正しい形でない"),
                         (longName, "47800", "長すぎる"), ("12345", "47800", "正しい形でない"),
                         ("vpn_example.net", "47800", "使えない文字"), ("vpn.example.net,b.example", "47800", "使えない文字"), ("ｖｐｎ.example.net", "47800", "使えない文字"),
                         ("例え.jp", "47800", "使えない文字"), ("a;rm", "1", "使えない文字"), ("$(id)", "1", "使えない文字"), ("a'b", "1", "使えない文字"), ("a\"b", "1", "使えない文字"),
                         ("a/b", "1", "使えない文字"), ("a\\b", "1", "使えない文字"), ("-etc", "1", "正しい形でない"), ("--dry-run", "1", "正しい形でない"), ("a\u{0}b", "1", "空白")] {
        let r = validateEndpoints(rows([(h, p)]))
        let why = reasons(r)
        check(!passes(r) && why.contains { $0.hasPrefix("1 件目: ") && $0.contains(word) }, "接続先 \"\(h.prefix(20).replacingOccurrences(of: "\n", with: "\\n"))\":\"\(p)\" は弾く (\(word))", "\(why)")
    }
    // 一覧: 件数
    check(reasons(validateEndpoints([])) == ["接続先が 1 件も無い (1 件以上が要る)"], "接続先が 0 件 → 弾く")
    let sixteen = (1...16).map { ("h\($0).example", "47800") }
    if case .success(let v) = validateEndpoints(rows(sixteen)) { check(v.items.count == 16 && v.argument.split(separator: ",").count == 16, "接続先が 16 件 → 通る") } else { check(false, "接続先が 16 件 → 通る") }
    let seventeen = reasons(validateEndpoints(rows(sixteen + [("h17.example", "47800")])))
    check(seventeen == ["接続先が多すぎる (17 件。16 件まで)"], "接続先が 17 件 → 弾く", "\(seventeen)")
    // 一覧: 重複 (名前の大文字と小文字の違い・同じ件の繰り返し)。ポートかホストが違えば別の接続先
    let dup = reasons(validateEndpoints(rows([("vpn.example.net", "47800"), ("192.0.2.10", "47800"), ("VPN.Example.NET", "47800")])))
    check(dup.count == 1 && dup[0].hasPrefix("3 件目: 1 件目と重複"), "重複 (大文字と小文字の違い) → 弾く", "\(dup)")
    check(reasons(validateEndpoints(rows([("192.0.2.10", "1"), ("192.0.2.10", "1")]))).first?.hasPrefix("2 件目: 1 件目と重複") == true, "重複 (同じアドレスとポート) → 弾く")
    check(passes(validateEndpoints(rows([("vpn.example.net", "47800"), ("vpn.example.net", "47801"), ("vpn2.example.net", "47800")]))), "ホストかポートが違えば重複でない")
    // 一覧: 理由は全ての件について出す。1 件でも弾けば、渡す値はできない
    let multi = reasons(validateEndpoints(rows([("ok.example", "1"), ("", "1"), ("bad_host", "0"), ("ok.example", "1")])))
    check(multi.contains { $0.hasPrefix("2 件目: ホストが空") } && multi.contains { $0.hasPrefix("3 件目: ") && $0.contains("使えない文字") } && multi.contains { $0.hasPrefix("3 件目: ") && $0.contains("1〜65535") }
          && multi.contains { $0.hasPrefix("4 件目: 1 件目と重複") }, "複数の件の理由を全て出す", "\(multi)")
    // 渡す値の組み立て: 入力した文字列のまま (直さない)、順序も入力のまま、カンマ区切りの 1 つの文字列
    if case .success(let v) = validateEndpoints(rows([("VPN.Example.NET", "47800"), ("192.0.2.10", "47801"), ("b.example", "1")])) {
        check(v.argument == "VPN.Example.NET:47800,192.0.2.10:47801,b.example:1" && v.items == ["VPN.Example.NET:47800", "192.0.2.10:47801", "b.example:1"], "引数の組み立て: 入力のまま・順序のまま・カンマ区切り", v.argument)
        check(CtlSetting.endpoints(v).args == ["set-endpoints", "VPN.Example.NET:47800,192.0.2.10:47801,b.example:1"], "set-endpoints の引数は、固定の語と値 1 つ")
        check(v.argument.utf8.allSatisfy { c in (c >= 0x30 && c <= 0x39) || (c >= 0x41 && c <= 0x5a) || (c >= 0x61 && c <= 0x7a) || ".-:,".utf8.contains(c) }, "検査を通った値は、半角の英数字と . - : , だけ")
    } else { check(false, "引数の組み立て") }
    // 最大の一覧でも、検査を通った値は上限の長さに収まる
    let maxHost = [String(repeating: "a", count: 63), String(repeating: "b", count: 63), String(repeating: "c", count: 63), String(repeating: "d", count: 61)].joined(separator: ".")
    check(maxHost.count == 253 && passes(validateEndpoints(rows([(maxHost, "65535")]))), "253 文字のホストは通る (1 件 259 文字)")
    // 分け方: 最後の : で分ける。分けて戻すと元の文字列
    check(splitEndpoint("vpn.example.net:47800") == EndpointRow(host: "vpn.example.net", port: "47800") && splitEndpoint("nohost") == EndpointRow(host: "nohost", port: "")
          && splitEndpoint("[::1]:5") == EndpointRow(host: "[::1]", port: "5") && splitEndpoint(":5") == EndpointRow(host: "", port: "5") && splitEndpoint("") == EndpointRow(host: "", port: ""), "接続先の分け方")
    // カンマ区切りの文字列の検査 (実行の直前の確かめと同じ関数)
    check(passes(validateEndpointArgument("vpn.example.net:47800,192.0.2.10:47800")), "カンマ区切り: 正しい一覧は通る")
    for bad in ["", ",", "a.example:1,", ",a.example:1", "a.example:1,,b.example:1", "a.example:1 ,b.example:1", "a.example:1, b.example:1", "a.example", "a.example:1,a.example:1", "a.example:1;id", "-etc:1"] {
        check(!passes(validateEndpointArgument(bad)), "カンマ区切り: \"\(bad)\" は弾く")
    }
    // 待ち受けのポート
    if case .success(let v) = validateListenPort("47801") { check(v.port == 47801 && v.argument == "47801" && CtlSetting.listen(v).args == ["set-listen", "47801"], "待ち受けポート 47801 → set-listen 47801 (渡すのはポートだけ)") } else { check(false, "待ち受けポート 47801") }
    check(passes(validateListenPort("1")) && passes(validateListenPort("65535")), "待ち受けポートの端 (1・65535) は通る")
    for bad in ["", "0", "65536", "047801", " 47801", "47801 ", ":47801", "0.0.0.0:47801", "-1", "４７８０１", "47801,1", "abc"] {
        let why = reasons(validateListenPort(bad))
        check(!passes(validateListenPort(bad)) && why.count == 1 && (why[0].contains("1〜65535") || why[0] == "ポートが空"), "待ち受けポート \"\(bad)\" は弾く", "\(why)")
    }
}

// ---------------------------------------------------------------- 固定アクションの許可リスト

do {
    // 従来のアクションは、足す前と同じ形で通る
    for a in [["start"], ["stop"], ["restart"], ["log", "200"], ["log", "1"], ["log", "5000"]] { check(ctlArgsAllowed(a), "許可リスト: \(a.joined(separator: " ")) は通る") }
    // 新しいアクションは、検査を通る値 1 つの形だけ
    check(ctlArgsAllowed(["set-endpoints", "vpn.example.net:47800,192.0.2.10:47800"]) && ctlArgsAllowed(["set-listen", "47800"]), "許可リスト: set-endpoints / set-listen は、検査を通る値 1 つで通る")
    for a in [[], [""], ["status"], ["service-state"], ["--dry-run", "start"], ["uninstall"], ["set-psk", "x"], ["set-endpoints"], ["set-listen"], ["start", "x"], ["stop", "--force"], ["restart", "now"],
              ["log"], ["log", "0"], ["log", "5001"], ["log", "abc"], ["log", "200", "x"], ["log", "-5"], ["log", "0200"],
              ["set-endpoints", ""], ["set-endpoints", "a.example"], ["set-endpoints", "a.example:1", "b.example:1"], ["set-endpoints", "a.example:1 b.example:1"], ["set-endpoints", "a.example:0"],
              ["set-endpoints", "a.example:1,a.example:1"], ["set-endpoints", "-etc:1"], ["set-endpoints", "a.example:1;id"], ["set-endpoints", "$(id):1"], ["set-endpoints", (1...17).map { "h\($0).example:1" }.joined(separator: ",")],
              ["set-listen", "0"], ["set-listen", "65536"], ["set-listen", ":47800"], ["set-listen", "47800", "1"], ["set-listen", " 47800"], ["set-listen", "047800"],
              ["Start"], ["set-Endpoints", "a.example:1"], ["start "]] as [[String]] {
        check(!ctlArgsAllowed(a), "許可リスト: \(a) は通らない")
    }
    // 開始・停止・再起動の一覧 (ボタン) に、設定の書き換えは混ざらない
    check(!CtlAction.allCases.map { $0.rawValue }.contains { $0.hasPrefix("set-") } && CtlAction(rawValue: "set-endpoints") == nil && CtlAction(rawValue: "set-listen") == nil, "設定の書き換えは、開始・停止・再起動の一覧に混ざらない")
}

// 適用の実行 (代役): 渡る引数・成功と出力・失敗の理由・許可リスト外を実行しないこと
guard case .success(let goodEndpoints) = validateEndpoints(rows([("vpn.example.net", "47800"), ("192.0.2.10", "47801")])), case .success(let goodPort) = validateListenPort("47801") else {
    check(false, "適用の試験の準備")
    exit(1)
}
for mode in [CtlMode.direct, CtlMode.script] {
    try? FileManager.default.removeItem(atPath: callLog)
    let r = CtlRunner(path: fakeCtl, mode: mode)
    let me = getuid()
    let ep = r.apply(.endpoints(goodEndpoints))
    check(ep.ok && !ep.cancelled && ep.output.contains("設定を書き換えた") && ep.output.contains("反映は再起動後"), "[\(mode)] 接続先の適用: 成功と root 側の出力", "\(ep)")
    let ls = r.apply(.listen(goodPort))
    check(!ls.ok && !ls.cancelled && ls.output.contains("この設定の役割は initiator") && ls.output.contains("何も変えていない"), "[\(mode)] 待ち受けポートの適用の失敗: root 側の理由がそのまま結果に入る", "\(ls)")
    check(calls() == ["uid=\(me) args=set-endpoints vpn.example.net:47800,192.0.2.10:47801", "uid=\(me) args=set-listen 47801"], "[\(mode)] 代役が受け取った引数 (固定の語と、値 1 つ。再起動は呼ばない)", "\(calls())")
    // 許可リストに無い形は、代役まで届かない
    try? FileManager.default.removeItem(atPath: callLog)
    for a in [["status"], ["set-endpoints", "a.example:1;id"], ["set-listen", "0"], ["start", "x"], ["set-endpoints", "a.example:1", "b.example:1"], []] as [[String]] {
        let x = r.run(args: a, prompt: "")
        check(!x.ok && !x.cancelled && x.output.hasPrefix("実行しない: "), "[\(mode)] 許可リストに無い引数 \(a) は実行しない", "\(x)")
    }
    check(calls().isEmpty, "[\(mode)] 許可リストに無い引数では、代役が 1 度も呼ばれない", "\(calls())")
    // 足したあとも、従来のアクションの引数は変わらない
    _ = r.run(.start); _ = r.run(.restart); _ = r.log(lines: 3)
    check(calls() == ["uid=\(me) args=start", "uid=\(me) args=restart", "uid=\(me) args=log 3"], "[\(mode)] 従来のアクションの引数は変わらない", "\(calls())")
}
// 管理者の確認を挟む経路: 設定の適用も、lovyanvpnctl までの全経路の検査を通らなければ実行しない (確認のダイアログも出さない)
do {
    try? FileManager.default.removeItem(atPath: callLog)
    let ep = CtlRunner(path: fakeCtl, mode: .admin).apply(.endpoints(goodEndpoints))
    let ls = CtlRunner(path: fakeCtl, mode: .admin).apply(.listen(goodPort))
    check(!ep.ok && !ep.cancelled && ep.output.hasPrefix("実行しない: ") && !ls.ok && ls.output.hasPrefix("実行しない: ") && calls().isEmpty,
          "[admin] 設定の適用も、経路の検査に通らない lovyanvpnctl は実行しない", "\(ep) \(ls) \(calls())")
    let none = CtlRunner(path: tmp.appendingPathComponent("none").path, mode: .admin).apply(.listen(goodPort))
    check(!none.ok && none.output.hasPrefix("実行しない: "), "[admin] lovyanvpnctl が無い: 設定の適用も実行しない", "\(none)")
    // 拒否の理由が経路の検査のものであること (実物の一時ディレクトリで、所有者の代役なし = 製品と同じ基準)
    let realBase = String(cString: realpath(tmp.path, nil))
    check(checkRootOwnedExecutable(realBase + "/real/lovyanvpnctl") != nil, "[admin] 設定の適用が通る経路の検査は、従来のアクションと同じ関数 (利用者の所有する配置を通さない)")
    // 途中の symlink (parent -> /bin) を通した経路も、設定の適用で拒否する (APR-1 の再現と同じ配置)
    let base = String(cString: realpath(tmp.path, nil))
    let via = CtlRunner(path: base + "/parent/ls", mode: .admin).apply(.endpoints(goodEndpoints))
    check(!via.ok && via.output.hasPrefix("実行しない: "), "[admin] 途中に symlink のある経路: 設定の適用も実行しない", "\(via)")
    // 実行する AppleScript: 値は 1 つの単語として引用される
    let s = ctlAppleScript(path: defaultCtlPath, args: CtlSetting.endpoints(goodEndpoints).args, admin: true, prompt: "確認")
    check(s == "do shell script \"'/usr/local/lovyanvpn/bin/lovyanvpnctl' 'set-endpoints' 'vpn.example.net:47800,192.0.2.10:47801' 2>&1\" with prompt \"確認\" with administrator privileges without altering line endings", "設定の適用の AppleScript", s)
}

// ---------------------------------------------------------------- 反映待ちの管理 (保存済みの値と公開値。AVR-1 / AVR-2)

func responder(_ edits: [String: Any?] = [:]) -> StatusSource {
    var e: [String: Any?] = ["role": "responder", "version": "stage1-14", "listen": ":47800"]
    for (k, v) in edits { e[k] = v }
    return sample(e)
}
func endpointsSetting(_ s: String) -> CtlSetting {
    if case .success(let v) = validateEndpointArgument(s) { return .endpoints(v) }
    fatalError("試験の準備: 検査を通らない \(s)")
}
func listenSetting(_ s: String) -> CtlSetting {
    if case .success(let v) = validateListenPort(s) { return .listen(v) }
    fatalError("試験の準備: 検査を通らない \(s)")
}
func unconfirmed(_ s: PendingState) -> Bool { if case .unconfirmed = s { return true } else { return false } }
do {
    let pubA = ["a.example:1", "b.example:2"]
    let fresh = { (list: [String]) in evaluate(initiator(["endpoints": list]), now: at(1)) }
    let hosts = { (e: EditStart?) in (e?.rows ?? []).map { "\($0.host):\($0.port)" } }

    // 反映待ちが無いとき: 編集の元は公開値、案内は無い
    var p = PendingSettings()
    check(p.saved == nil && p.state(fresh(pubA)) == .none && p.note(fresh(pubA)).isEmpty, "反映待ちなし: 案内は空")
    check(p.editStart(fresh(pubA)) == EditStart(kind: .endpoints, basis: .published, rows: rows([("a.example", "1"), ("b.example", "2")]), port: ""), "反映待ちなし: 編集の元は公開値")
    check(!p.observe(fresh(pubA)) && p.saved == nil, "反映待ちなし: 観測しても何も起きない")
    let none = p.editStart(evaluate(initiator(["endpoints": nil]), now: at(1)))
    check(none?.basis == .empty && none?.rows == rows([("", "")]), "公開値が無い: 空から (1 行)")
    check(p.editStart(evaluate(.missing, now: at(1))) == nil, "状態ファイルが無い: 編集できない")

    // AVR-1: 連続 2 回の適用。2 回目の編集の元は、1 回目に適用した値 (公開値は起動時のまま)
    p.recordApplied(endpointsSetting("new.example:1,b.example:2"))
    check(!p.observe(fresh(pubA)) && p.saved != nil, "AVR-1: 適用の直後 (公開値は前のまま) は解消しない")
    check(p.state(fresh(pubA)) == .notReflected, "AVR-1: 新しい公開状態に別の値 → まだ反映されていない")
    check(p.note(fresh(pubA)) == "保存済みで、まだ反映されていない接続先: new.example:1、b.example:2。再起動すると反映されます。", "AVR-1: 未反映の案内", p.note(fresh(pubA)))
    let second = p.editStart(fresh(pubA))
    check(second?.basis == .saved && hosts(second) == ["new.example:1", "b.example:2"], "AVR-1: 再編集の元は保存済みの値 (公開値 a.example に戻らない)", "\(String(describing: second))")
    check(draftBasisNote(.saved).contains("保存済み") && draftBasisNote(.saved).contains("反映") && draftBasisNote(.published).isEmpty && draftBasisNote(.empty).contains("空から"), "AVR-1: 編集の元の断り書き")
    // 2 行目だけを変えて適用した値 (1 行目は 1 回目の変更のまま)
    var edited = second!.rows
    edited[1].host = "second.example"
    if case .success(let v) = validateEndpoints(edited) {
        check(CtlSetting.endpoints(v).args == ["set-endpoints", "new.example:1,second.example:2"], "AVR-1: 2 回目に渡す値は、1 回目の変更を含む", "\(CtlSetting.endpoints(v).args)")
        p.recordApplied(.endpoints(v))
    } else { check(false, "AVR-1: 2 回目の検査") }
    check(!p.observe(fresh(["new.example:1", "b.example:2"])) && p.state(fresh(["new.example:1", "b.example:2"])) == .notReflected, "AVR-1: 置き換わった前の値との一致では解消しない")
    // 古い内容を公開値として出している間も、元は保存済みの値
    check(p.editStart(evaluate(initiator(["endpoints": pubA]), now: at(120)))?.basis == .saved, "AVR-1: 公開状態が古くても、再編集の元は保存済みの値")
    // 役割が違う (保存済みは接続先、今の役割は responder) → 保存済みの値を元にしない
    let other = p.editStart(evaluate(responder(), now: at(1)))
    check(other == EditStart(kind: .listen, basis: .published, rows: [], port: "47800"), "AVR-1: 役割が違えば、保存済みの値を元にしない", "\(String(describing: other))")
    check(unconfirmed(p.state(evaluate(responder(), now: at(1)))) && !p.observe(evaluate(responder(), now: at(1))), "役割が違う公開状態: 確認できない (解消しない)")

    // AVR-2: 信頼できない状態での一致では解消しない (「現在は確認できない」と出す)
    let saved = ["new.example:1", "second.example:2"]
    let cases: [(String, Evaluation)] = [
        ("古い running の一致値", evaluate(initiator(["endpoints": saved]), now: at(120))),
        ("先の時刻の一致値", evaluate(initiator(["endpoints": saved]), now: at(-60))),
        ("書く間隔が範囲外の一致値", evaluate(initiator(["endpoints": saved, "interval_sec": 1e308]), now: at(1))),
        ("読めない時刻の一致値", evaluate(initiator(["endpoints": saved, "updated_at": "2026-02-30T00:00:00Z"]), now: at(1))),
        ("知らない state の一致値", evaluate(initiator(["endpoints": saved, "state": "paused"]), now: at(1))),
        ("停止の記録の一致値", evaluate(initiator(["endpoints": saved, "state": "stopped"]), now: at(1))),
        ("ずっと前の停止の記録の一致値", evaluate(initiator(["endpoints": saved, "state": "stopped"]), now: at(86400))),
        ("状態ファイルが無い", evaluate(.missing, now: at(1))),
        ("壊れた JSON", evaluate(.data(Data("{".utf8)), now: at(1))),
    ]
    for (name, ev) in cases {
        var q = p
        check(!reflectionObservable(ev) && !q.observe(ev) && q.saved == p.saved, "AVR-2: \(name) では解消しない", "\(ev.health)")
        check(unconfirmed(q.state(ev)) && q.note(ev).contains("現在は確認できない") && !q.note(ev).contains("まだ反映されていない"), "AVR-2: \(name) → 「現在は確認できない」(未反映とは出さない)", q.note(ev))
    }
    // 新しい running だが、比べられる値が無い → 確認できない (解消もしない)
    for (name, v) in [("項目が無い", nil), ("型が違う", "a.example:1")] as [(String, Any?)] {
        let ev = evaluate(initiator(["endpoints": v]), now: at(1))
        var q = p
        check(!q.observe(ev) && unconfirmed(q.state(ev)), "AVR-2: 新しい running で接続先の\(name) → 確認できない (解消しない)")
    }
    check(p.state(fresh(["second.example:2", "new.example:1"])) == .notReflected, "AVR-2: 順序が違えば一致ではない")
    // 未接続 (新しい running。鍵世代なし) の一致値は、観測に使える
    do {
        var q = p
        let ev = evaluate(initiator(["endpoints": saved, "established": false]), now: at(1))
        check(ev.health == .noLink && q.observe(ev) && q.saved == nil, "AVR-2: 新しい running (未接続) の一致値で解消する")
    }
    // 新しい running の境界 (20 秒以内) の一致値で解消し、そのあとは作り直さない
    do {
        var q = p
        check(!q.observe(evaluate(initiator(["endpoints": saved]), now: at(20.5))), "AVR-2: 新しいと見なす範囲を過ぎた一致値では解消しない")
        check(q.observe(evaluate(initiator(["endpoints": saved]), now: at(19.5))) && q.saved == nil, "AVR-2: 範囲内の一致値で解消する")
    }
    check(p.observe(fresh(saved)) && p.saved == nil, "AVR-2: 新しい公開状態で一致を観測 → 解消")
    check(p.state(fresh(saved)) == .none && p.note(fresh(saved)).isEmpty, "AVR-2: 解消したあとの案内は空")
    let after: [(String, Evaluation)] = [
        ("一致→別値", fresh(["external.example:3"])),
        ("一致→項目の欠落", evaluate(initiator(["endpoints": nil]), now: at(1))),
        ("一致→ファイルの欠落", evaluate(.missing, now: at(1))),
        ("一致→古い状態", evaluate(initiator(["endpoints": pubA]), now: at(120))),
        ("一致→停止の記録", evaluate(initiator(["endpoints": pubA, "state": "stopped"]), now: at(1))),
    ]
    for (name, ev) in after {
        check(!p.observe(ev) && p.saved == nil && p.state(ev) == .none && p.note(ev).isEmpty, "AVR-2: \(name) で、反映待ちを作り直さない", p.note(ev))
    }
    check(p.editStart(fresh(["external.example:3"])) == EditStart(kind: .endpoints, basis: .published, rows: rows([("external.example", "3")]), port: ""), "AVR-2: 解消したあとの編集の元は公開値")
    // 解消したあとの新しい適用は、新しい反映待ち
    p.recordApplied(endpointsSetting("c.example:3"))
    check(p.state(fresh(saved)) == .notReflected && p.editStart(fresh(saved))?.basis == .saved, "解消したあとに適用すれば、新しい反映待ちになる")

    // 待ち受けポートも同じ扱い
    var l = PendingSettings()
    let lfresh = { (raw: String) in evaluate(responder(["listen": raw]), now: at(1)) }
    check(l.editStart(lfresh(":47800")) == EditStart(kind: .listen, basis: .published, rows: [], port: "47800"), "待ち受けポート: 反映待ちなしの編集の元は公開値")
    l.recordApplied(listenSetting("47801"))
    check(l.editStart(lfresh(":47800")) == EditStart(kind: .listen, basis: .saved, rows: [], port: "47801"), "AVR-1: 待ち受けポートの再編集の元は保存済みのポート (公開値 47800 に戻らない)")
    check(l.note(lfresh(":47800")) == "保存済みで、まだ反映されていない待ち受けポート: 47801。再起動すると反映されます。", "待ち受けポート: 未反映の案内", l.note(lfresh(":47800")))
    check(!l.observe(evaluate(responder(["listen": ":47801"]), now: at(120))) && l.note(evaluate(responder(["listen": ":47801"]), now: at(120))).contains("現在は確認できない"), "AVR-2: 待ち受けポートも、古い一致値では解消しない")
    check(unconfirmed(l.state(lfresh("47801"))) && !l.observe(lfresh("47801")), "AVR-2: 「アドレス:ポート」として読めない listen は、比べない (確認できない)")
    check(unconfirmed(l.state(evaluate(initiator(), now: at(1)))), "AVR-2: 待ち受けポートの反映待ちで役割が initiator → 確認できない")
    var l2 = l
    check(l2.observe(lfresh("127.0.0.1:47801")) && l2.saved == nil, "AVR-2: 束縛アドレスつきの listen でも、ポートの一致で解消する")
    check(l.observe(lfresh(":47801")) && l.saved == nil, "AVR-2: 待ち受けポートの一致を観測 → 解消")
    for (name, ev) in [("別値", lfresh(":47999")), ("欠落", evaluate(responder(["listen": nil]), now: at(1)))] {
        check(!l.observe(ev) && l.note(ev).isEmpty && l.editStart(ev)?.basis != .saved, "AVR-2: 待ち受けポートの一致→\(name) で、反映待ちを作り直さない")
    }
}

// ---------------------------------------------------------------- プロファイル: 名前の検査と許可リスト

func pname(_ s: String) -> ValidatedProfileName {
    if case .success(let v) = validateProfileName(s) { return v }
    fatalError("試験の準備: 検査を通らない名前 \(s)")
}
do {
    for good in ["default", "office", "a", "0", "9lives", "home-2", "a-", "a--b", String(repeating: "a", count: 32), "0123456789abcdefghijklmnopqrstuv"] {
        check(passes(validateProfileName(good)), "プロファイルの名前: \"\(good)\" は通る")
    }
    for (bad, why) in [("", "空"), (String(repeating: "a", count: 33), "33 文字"), ("-a", "先頭がハイフン"), ("Office", "大文字"), ("a b", "空白"), (" a", "先頭の空白"), ("a ", "末尾の空白"),
                       ("a\n", "末尾の改行"), ("a.b", "ピリオド"), ("a/b", "スラッシュ"), ("../x", "親ディレクトリ"), ("a_b", "下線"), ("a;id", "シェルの記号"), ("$(id)", "コマンド置換"),
                       ("a'b", "引用符"), ("ａ", "全角の英字"), ("１", "全角の数字"), ("プロファイル", "日本語"), ("a\u{0}b", "NUL"), ("--dry-run", "オプションの形"), ("-etc", "オプションの形 2")] {
        let r = validateProfileName(bad)
        check(!passes(r) && reasons(r).count == 1 && reasons(r)[0].contains("規則に合わない"), "プロファイルの名前: \(why) は弾く", "\(r)")
    }
    check(reasons(validateProfileName(String(repeating: "X", count: 500)))[0].count < 200, "プロファイルの名前: 長い入力を、理由にそのまま出さない")
    // 許可リスト: 固定の語と、検査を通る名前だけ
    for a in [["switch", "office"], ["add-profile", "office"], ["remove-profile", "office"], ["rename-profile", "office", "work"], ["switch", "0"], ["rename-profile", "a", "b-2"]] {
        check(ctlArgsAllowed(a), "許可リスト: \(a.joined(separator: " ")) は通る")
    }
    for a in [["switch"], ["switch", ""], ["switch", "Office"], ["switch", "a", "b"], ["switch", "a b"], ["switch", "-a"], ["switch", "a;id"], ["switch", "../x"], ["switch", "--"], ["Switch", "a"],
              ["add-profile"], ["add-profile", "a", "{}"], ["add-profile", "a.json"], ["add-profile", "A"],
              ["remove-profile"], ["remove-profile", "a", "b"], ["remove-profile", "*"], ["remove-profile", "a/b"],
              ["rename-profile"], ["rename-profile", "a"], ["rename-profile", "a", "a"], ["rename-profile", "a", "B"], ["rename-profile", "A", "b"], ["rename-profile", "a", "b", "c"], ["rename-profile", "a", ""],
              ["profiles"], ["migrate-profiles"], ["switch-profile", "a"], ["--dry-run", "switch", "a"]] as [[String]] {
        check(!ctlArgsAllowed(a), "許可リスト: \(a) は通らない")
    }
    check(ProfileOp.switchTo(pname("office")).args == ["switch", "office"] && ProfileOp.remove(pname("office")).args == ["remove-profile", "office"]
          && ProfileOp.rename(from: pname("office"), to: pname("work")).args == ["rename-profile", "office", "work"], "プロファイルの操作: 渡す引数は、固定の語と名前だけ")
    check(!CtlAction.allCases.map { $0.rawValue }.contains { $0.contains("profile") || $0 == "switch" }, "プロファイルの操作は、開始・停止・再起動の一覧に混ざらない")
    let s = ctlAppleScript(path: defaultCtlPath, args: ProfileOp.switchTo(pname("office")).args, admin: true, prompt: "確認")
    check(s == "do shell script \"'/usr/local/lovyanvpn/bin/lovyanvpnctl' 'switch' 'office' 2>&1\" with prompt \"確認\" with administrator privileges without altering line endings", "切り替えの AppleScript", s)
    // 追加する内容: アプリが見るのは、空でないことと大きさだけ
    check(profileJSONProblem("") != nil && profileJSONProblem(" \n\t") != nil && profileJSONProblem("{}") == nil && profileJSONProblem("not json") == nil, "追加する内容: 空だけを断る (中身は root 側が検査する)")
    check(profileJSONProblem(String(repeating: "a", count: maxProfileBytes)) == nil && profileJSONProblem(String(repeating: "a", count: maxProfileBytes + 1))?.contains("大きすぎる") == true, "追加する内容: 大きさの上限は root 側と同じ 64 KiB")
    let sum = profileJSONSummary("{\"role\":\"initiator\",\"psk\":\"TOPSECRET-PSK\",\"peer_public_key\":\"PEERKEY\"}")
    check(sum.contains("peer_public_key, psk, role") && !sum.contains("TOPSECRET") && !sum.contains("PEERKEY") && !sum.contains("initiator"), "追加する内容の要約: 項目の名前だけを出し、値は出さない", sum)
    check(profileJSONSummary("TOPSECRET not json").contains("読めない") && !profileJSONSummary("TOPSECRET not json").contains("TOPSECRET"), "追加する内容の要約: JSON でない内容も、中身は出さない")
    check(!profileJSONSummary("[\"TOPSECRET\"]").contains("TOPSECRET"), "追加する内容の要約: オブジェクトでない JSON も、中身は出さない")
}

// ---------------------------------------------------------------- プロファイル: 一覧の表示

/// 実機 (stage1-15) が書く形: プロファイルの名前と一覧を足したもの。
func profiled(_ edits: [String: Any?] = [:]) -> StatusSource {
    var e: [String: Any?] = ["role": "initiator", "version": "stage1-15", "endpoints": ["vpn.example.net:47800"], "profile": "default", "profiles": ["default", "office", "work"]]
    for (k, v) in edits { e[k] = v }
    return sample(e)
}
func rowText(_ rows: [ProfileRow]) -> String { rows.map { "\($0.name)[\($0.mark)]\($0.canSwitch ? "S" : "-")\($0.canRemove ? "R" : "-")" }.joined(separator: " ") }
do {
    let ev = evaluate(profiled(), now: at(1))
    let info = profilesInfo(ev)
    check(ev.health == .connected && info == ProfilesInfo(names: ["default", "office", "work"], running: "default", note: ""), "プロファイル: 一覧と、動いているものを読む", "\(info)")
    check(rowText(profileRows(info, ev, pendingTarget: nil)) == "default[有効]-- office[]SR work[]SR", "プロファイルの行: 有効なものは切り替えも削除も出さない", rowText(profileRows(info, ev, pendingTarget: nil)))
    check(profileRows(info, ev, pendingTarget: nil)[0].removeNote.contains("有効なプロファイルは削除できない") && profileRows(info, ev, pendingTarget: nil)[1].removeNote.isEmpty, "プロファイルの行: 削除できない理由を持つ")
    // 切り替え待ち (office へ切り替え済みで、公開状態はまだ default): 切り替え先は削除できず、元へ戻す切り替えはできる
    let pend = profileRows(info, ev, pendingTarget: "office")
    check(rowText(pend) == "default[有効]S- office[切り替え先 (反映の確認待ち)]-- work[]SR", "プロファイルの行: 切り替え待ちの先は削除できない。元のプロファイルへ戻す切り替えは出す", rowText(pend))
    check(pend[1].removeNote.contains("切り替え先"), "プロファイルの行: 切り替え待ちの先を削除できない理由")
    // 古い状態・停止の記録: 「最後に読めた時点で有効」。切り替えはどれにも出す (root 側が、既に有効なら何も変えない)
    for (name, old) in [("古い状態", evaluate(profiled(), now: at(120))), ("停止の記録", evaluate(profiled(["state": "stopped"]), now: at(1)))] {
        let rows = profileRows(profilesInfo(old), old, pendingTarget: nil)
        check(rowText(rows) == "default[最後に読めた時点で有効]S- office[]SR work[]SR", "プロファイルの行 (\(name)): 有効と断定せず、切り替えはどれにも出す", rowText(rows))
    }
    // 有効なものを判定できない: 名前を変えた直後 (profile が一覧に無い)・profile が無い・型違い → 削除はどれにも出さない
    for (name, src) in [("一覧に無い名前", profiled(["profile": "old-name"])), ("profile が無い", profiled(["profile": nil])), ("profile の型違い", profiled(["profile": 7])), ("profile が規則外", profiled(["profile": "../x"]))] {
        let e = evaluate(src, now: at(1))
        let i = profilesInfo(e)
        let rows = profileRows(i, e, pendingTarget: nil)
        check(e.health == .connected && rowText(rows) == "default[]S- office[]S- work[]S-" && i.note.contains("削除は出さない") && rows[0].removeNote.contains("判定できない"), "プロファイル (\(name)): 状態は接続中のまま、削除はどれにも出さない", "\(rowText(rows)) / \(i.note)")
    }
    // 一覧が無い (古いサービス)・型違い・空: 行は出さず、理由を出す。状態の表示は変えない
    let none = evaluate(profiled(["profiles": nil, "profile": nil]), now: at(1))
    check(none.health == .connected && profilesInfo(none).names.isEmpty && profilesInfo(none).note.contains("stage1-15 以降"), "プロファイル: 一覧が無い (古いサービス) → 無いと出し、状態は接続中のまま", profilesInfo(none).note)
    let badType = evaluate(profiled(["profiles": "default"]), now: at(1))
    check(badType.health == .connected && profilesInfo(badType).names.isEmpty && profilesInfo(badType).note.contains("読めない"), "プロファイル: 一覧の型違い → 読めないと出し、状態は接続中のまま")
    check(evaluate(profiled(["profiles": [1, 2]]), now: at(1)).health == .connected && evaluate(profiled(["profile": ["a"]]), now: at(1)).health == .connected, "プロファイル: 項目の型違いで、状態の読み取りを失敗させない")
    check(profilesInfo(evaluate(profiled(["profiles": [String]()]), now: at(1))).note.contains("空"), "プロファイル: 空の一覧")
    // 規則に合わない名前・重複・上限超えは、行にしない (ボタンから渡る名前は、必ず検査を通る)
    let odd = profilesInfo(evaluate(profiled(["profiles": ["default", "Bad Name", "../x", "default", "office", "a;id"]]), now: at(1)))
    check(odd.names == ["default", "office"] && odd.note.contains("4 件は表示しない"), "プロファイル: 規則に合わない名前と重複は表示しない", "\(odd)")
    let many = profilesInfo(evaluate(profiled(["profiles": (1...40).map { "p\($0)" }, "profile": "p1"]), now: at(1)))
    check(many.names.count == maxProfiles && many.note.contains("8 件は表示しない"), "プロファイル: 上限の 32 件まで", "\(many.names.count) \(many.note)")
    check(profilesInfo(evaluate(.missing, now: at(1))).names.isEmpty && profilesInfo(evaluate(.missing, now: at(1))).note.contains("追加はできる"), "プロファイル: 状態ファイルが無い → 一覧なし")
    // 従来の項目だけの内容 (stage1-14 以前) は、従来どおり読める
    check(evaluate(initiator(), now: at(1)).health == .connected && settingsInfo(evaluate(profiled(), now: at(1))).editable == .endpoints, "プロファイルの項目の有無は、状態と設定の読み取りを変えない")
}

// ---------------------------------------------------------------- プロファイル: 切り替えの反映待ち (AVR-1 / AVR-2 と同じ基準)

do {
    // 公開状態の更新時刻は sampleTime。切り替えの完了が、それより前 (before) か後 (after) かで分ける
    let before = at(-10), after = at(0.5)
    let onDefault = { (now: TimeInterval) in evaluate(profiled(), now: at(now)) }
    let onOffice = { (now: TimeInterval) in evaluate(profiled(["profile": "office"]), now: at(now)) }
    var p = PendingSwitch()
    check(p.target == nil && p.note(onDefault(1)).isEmpty && p.state(onDefault(1)) == .none && !p.observe(onOffice(1)) && p.confirmed == nil, "切り替え: 何もしていなければ、案内も反映済みも無い")
    p.recordSwitched(pname("office"), at: before)
    check(p.target == "office" && p.state(onDefault(1)) == .notReflected && p.note(onDefault(1)).contains("まだ default") && !p.note(onDefault(1)).contains("反映済み"), "切り替え: 新しい running がまだ前のプロファイル → 反映済みにしない", p.note(onDefault(1)))
    check(!p.observe(onDefault(1)) && p.target == "office", "切り替え: 前のプロファイルの観測では解消しない")
    // 名前が一致していても、反映の観測に使えない公開状態では解消しない
    let unusable: [(String, Evaluation)] = [
        ("古い running", onOffice(120)),
        ("先の時刻", onOffice(-120)),
        ("範囲外の間隔", evaluate(profiled(["profile": "office", "interval_sec": 1e308]), now: at(1))),
        ("読めない時刻", evaluate(profiled(["profile": "office", "updated_at": "2026-02-30T00:00:00Z"]), now: at(1))),
        ("知らない state", evaluate(profiled(["profile": "office", "state": "paused"]), now: at(1))),
        ("停止の記録", evaluate(profiled(["profile": "office", "state": "stopped"]), now: at(1))),
        ("1 日前の停止の記録", evaluate(profiled(["profile": "office", "state": "stopped"]), now: at(86400))),
        ("片付けに失敗した停止", evaluate(profiled(["profile": "office", "state": "cleanup_failed"]), now: at(1))),
        ("ファイルなし", evaluate(.missing, now: at(1))),
        ("壊れた JSON", evaluate(.data(Data("{\"schema\":1,".utf8)), now: at(1))),
    ]
    for (name, ev) in unusable {
        var q = p
        check(!q.observe(ev) && q.target == "office" && q.confirmed == nil && unconfirmed(q.state(ev)) && q.note(ev).contains("現在は確認できない") && !q.note(ev).contains("反映済み"),
              "切り替え: \(name) の一致では反映済みにしない (「現在は確認できない」)", q.note(ev))
    }
    check(p.note(evaluate(profiled(["profile": "office", "state": "stopped"]), now: at(1))).contains("開始すると"), "切り替え: 停止中の案内は、開始すれば切り替え先で始まると伝える")
    // 新しい running でも、名前の項目が無い・型違いでは解消しない
    for (name, ev) in [("profile が無い", evaluate(profiled(["profile": nil]), now: at(1))), ("profile の型違い", evaluate(profiled(["profile": 3]), now: at(1)))] {
        var q = p
        check(!q.observe(ev) && unconfirmed(q.state(ev)), "切り替え: 新しい running で \(name) → 確認できない")
    }
    // 切り替えの完了より前に書かれた公開状態は、名前が一致していても反映と読まない
    // (切り替え先で既に動いていた前のプロセスが、起動し直しで終わる前に書いた内容かもしれない)
    var late = PendingSwitch()
    late.recordSwitched(pname("office"), at: after)
    check(onOffice(1).health == .connected && !late.observe(onOffice(1)) && late.target == "office" && unconfirmed(late.state(onOffice(1))) && late.note(onOffice(1)).contains("切り替えの完了より前"),
          "切り替え: 完了より前に書かれた新しい running の一致では、反映済みにしない", late.note(onOffice(1)))
    var edge = PendingSwitch()
    edge.recordSwitched(pname("office"), at: sampleTime)
    check(!edge.observe(onOffice(1)), "切り替え: 完了と同じ時刻に書かれた内容も、反映と読まない (後のものだけ)")
    // 完了より後に書かれた新しい running で一致 → 解消して「反映済み」
    check(p.observe(onOffice(1)) && p.target == nil && p.confirmed == "office" && p.isConfirmedNote && p.note(onOffice(1)) == "反映済み: プロファイル office で動いていることを確認した。", "切り替え: 完了より後の新しい running で一致 → 反映済み", p.note(onOffice(1)))
    var nl = PendingSwitch()
    nl.recordSwitched(pname("office"), at: before)
    check(nl.observe(evaluate(profiled(["profile": "office", "established": false]), now: at(1))), "切り替え: 未接続でも、新しい running なら反映を確認できる")
    // 解消は一方向: そのあとの別値・欠落・古い状態で、切り替え待ちを作り直さない
    for (name, ev) in [("別のプロファイル", onDefault(1)), ("項目の欠落", evaluate(profiled(["profile": nil]), now: at(1))), ("ファイルの欠落", evaluate(.missing, now: at(1))), ("古い状態", onDefault(120))] {
        var q = p
        check(!q.observe(ev) && q.target == nil && q.state(ev) == .none && !q.note(ev).contains("切り替えた"), "切り替え: 反映済み→\(name) で、切り替え待ちを作り直さない", q.note(ev))
    }
    // 「反映済み」は、新しい running が別のプロファイルを示したら消す (出し続けない)。確認できない間は消さない
    var q = p
    q.observe(onDefault(1))
    check(q.confirmed == nil && q.note(onDefault(1)).isEmpty, "切り替え: 反映済みのあと別のプロファイルを観測 → 「反映済み」を消す")
    var q2 = p
    q2.observe(onDefault(120))
    check(q2.confirmed == "office", "切り替え: 古い状態の別値では、「反映済み」を消さない")
    // 次の切り替えで、前の「反映済み」は消える。名前の変更は、切り替え待ちの先に追随する
    p.recordSwitched(pname("work"), at: before)
    check(p.confirmed == nil && p.target == "work" && !p.isConfirmedNote, "切り替え: 次の切り替えで、前の「反映済み」を消す")
    p.renamed(from: pname("work"), to: pname("job"))
    check(p.target == "job" && p.observe(evaluate(profiled(["profile": "job"]), now: at(1))) && p.confirmed == "job", "切り替え: 切り替え待ちの先の名前を変えたら、新しい名前で待つ")
    p.renamed(from: pname("job"), to: pname("job2"))
    check(p.confirmed == nil, "切り替え: 反映済みの名前を変えたら、古い名前の「反映済み」を消す")
    p.recordSwitched(pname("office"), at: before)
    p.observe(onOffice(1))
    p.clearConfirmed()
    check(p.confirmed == nil && p.note(onOffice(1)).isEmpty, "切り替え: 次の操作で「反映済み」を消す")
}

// ---------------------------------------------------------------- プロファイル: 操作の実行 (代役)

let pCtl = tmp.appendingPathComponent("pctl").path
let pLog = tmp.appendingPathComponent("pcalls.log").path
let pStdin = tmp.appendingPathComponent("pstdin.bin").path
let pFake = """
#!/bin/bash
echo "args=$*" >> \(shellQuote(pLog))
case "$1" in
  switch) [ "$2" = broken ] && { echo "switch: プロファイル broken が検査を通らない (何も変えていない)" >&2; echo "起動し直さない (切り替えていない)" >&2; exit 1; }; echo "有効なプロファイルを $2 に切り替えた"; echo "起動し直した。状態は sudo lovyanvpnctl status (接続まで数秒かかる)"; exit 0 ;;
  add-profile) /bin/cat > \(shellQuote(pStdin)); [ "$2" = dup ] && { echo "add-profile: プロファイル dup は既に在る (何も変えていない)" >&2; exit 1; }; echo "プロファイル $2 を足した"; exit 0 ;;
  remove-profile) [ "$2" = default ] && { echo "remove-profile: 有効なプロファイルは消せない (何も変えていない)" >&2; exit 1; }; echo "プロファイル $2 を消した"; exit 0 ;;
  rename-profile) echo "プロファイル $2 の名前を $3 に変えた"; exit 0 ;;
esac
echo "lovyanvpnctl: 使い方" >&2; exit 2
"""
FileManager.default.createFile(atPath: pCtl, contents: Data(pFake.utf8))
chmod(pCtl, 0o755)
func pcalls() -> [String] { ((try? String(contentsOfFile: pLog, encoding: .utf8)) ?? "").split(separator: "\n").map(String.init) }
for mode in [CtlMode.direct, CtlMode.script] {
    try? FileManager.default.removeItem(atPath: pLog)
    let r = CtlRunner(path: pCtl, mode: mode)
    let sw = r.profile(.switchTo(pname("office")))
    check(sw.ok && sw.output.contains("切り替えた") && sw.output.contains("起動し直した") && sw.airplay == nil, "[\(mode)] 切り替え: 成功と root 側の出力", "\(sw)")
    let bad = r.profile(.switchTo(pname("broken")))
    check(!bad.ok && !bad.cancelled && bad.output.contains("検査を通らない") && bad.output.contains("切り替えていない"), "[\(mode)] 切り替えの失敗: root 側の理由がそのまま結果に入る", "\(bad)")
    let rm = r.profile(.remove(pname("default")))
    check(!rm.ok && rm.output.contains("有効なプロファイルは消せない"), "[\(mode)] 有効なプロファイルの削除: root 側が断り、その理由が結果に入る", "\(rm)")
    check(r.profile(.remove(pname("office"))).ok && r.profile(.rename(from: pname("office"), to: pname("work"))).ok, "[\(mode)] 削除と名前の変更: 成功")
    // 追加: 内容は、変えずに標準入力で渡る (引数には入らない)。引用符・改行・日本語・シェルの記号を含む内容で確かめる
    let json = "{\n  \"role\": \"initiator\",\n  \"psk\": \"PSK'$(id)`x`\\\\ \\\"q\\\" 鍵\",\r\n  \"endpoints\": [\"a.example:1\"]\n}\n\n"
    let tempRoot = tmp.appendingPathComponent("add-tmp-\(mode)").path
    try! FileManager.default.createDirectory(atPath: tempRoot, withIntermediateDirectories: true)
    let add = r.addProfile(pname("office"), json: json, tempRoot: tempRoot)
    check(add.ok && add.output.contains("プロファイル office を足した"), "[\(mode)] 追加: 成功と root 側の出力", "\(add)")
    check(FileManager.default.contents(atPath: pStdin) == Data(json.utf8), "[\(mode)] 追加: 内容は 1 バイトも変えずに標準入力で渡る")
    check((try? FileManager.default.contentsOfDirectory(atPath: tempRoot)) == [], "[\(mode)] 追加: 一時ファイルとそのディレクトリを残さない", "\(String(describing: try? FileManager.default.contentsOfDirectory(atPath: tempRoot)))")
    let dup = r.addProfile(pname("dup"), json: "{}", tempRoot: tempRoot)
    check(!dup.ok && dup.output.contains("既に在る") && (try? FileManager.default.contentsOfDirectory(atPath: tempRoot)) == [], "[\(mode)] 追加の失敗: root 側の理由がそのまま結果に入り、一時ファイルも残さない", "\(dup)")
    check(pcalls() == ["args=switch office", "args=switch broken", "args=remove-profile default", "args=remove-profile office", "args=rename-profile office work", "args=add-profile office", "args=add-profile dup"],
          "[\(mode)] 代役が受け取った引数 (固定の語と名前だけ。追加する内容は引数に無い)", "\(pcalls())")
    let noTmp = r.addProfile(pname("office"), json: "{}", tempRoot: tmp.appendingPathComponent("no-such-dir").path)
    check(!noTmp.ok && noTmp.output.hasPrefix("実行しない: ") && pcalls().count == 7, "[\(mode)] 追加: 一時ファイルを置けなければ実行しない")
}
do {
    // 一時ファイルは、利用者だけが読める (700 のディレクトリの中の 600)。書き終えてから実行するまでの間に、権限を見る
    // (標準入力は、実行する側が安全に開いた fd から渡るので、代役の側からは一時ファイルの名前が見えない)
    var got: [String] = []
    let ok = CtlRunner(path: pCtl, mode: .direct).addProfile(pname("office"), json: "{}", tempRoot: tmp.path, afterWrite: { f in
        for p in [f, (f as NSString).deletingLastPathComponent] {
            var st = stat()
            lstat(p, &st)
            got.append("\(String(st.st_mode & 0o7777, radix: 8)) \((st.st_mode & S_IFMT) == S_IFREG ? "Regular File" : (st.st_mode & S_IFMT) == S_IFDIR ? "Directory" : "?") uid=\(st.st_uid == getuid())")
        }
    }).ok
    check(ok && got == ["600 Regular File uid=true", "700 Directory uid=true"], "追加: 一時ファイルは 600、置くディレクトリは 700", "\(got)")
}
do {
    try? FileManager.default.removeItem(atPath: pLog)
    try? FileManager.default.removeItem(atPath: pStdin)
    let admin = CtlRunner(path: pCtl, mode: .admin)
    let a = admin.profile(.switchTo(pname("office"))), b = admin.profile(.remove(pname("office"))), c = admin.profile(.rename(from: pname("a"), to: pname("b")))
    let tempRoot = tmp.appendingPathComponent("add-tmp-admin").path
    try! FileManager.default.createDirectory(atPath: tempRoot, withIntermediateDirectories: true)
    let d = admin.addProfile(pname("office"), json: "{\"psk\":\"SECRET\"}", tempRoot: tempRoot)
    check([a, b, c, d].allSatisfy { !$0.ok && !$0.cancelled && $0.output.hasPrefix("実行しない: ") } && pcalls().isEmpty, "[admin] プロファイルの操作も、経路の検査に通らない lovyanvpnctl は実行しない", "\(a) \(d) \(pcalls())")
    check((try? FileManager.default.contentsOfDirectory(atPath: tempRoot)) == [] && !FileManager.default.fileExists(atPath: pStdin), "[admin] 検査に通らなければ、追加する内容を一時ファイルにも書き出さない")
}

// ---------------------------------------------------------------- AirPlay 連動: 固定のコマンド

do {
    // 製品が root で実行する文字列そのもの (道具が system のとき)。利用者の入力は入らず、毎回同じ
    let onCmd = "apf() { echo \"@@lovyanvpn-airplay=failed:$1\"; exit 0; }; "
        + "'/usr/bin/defaults' write '/Library/Preferences/com.apple.airplay' 'forceAirPlay2NTP' -int 1 2>&1 || apf write; "
        + "'/usr/bin/defaults' write '/var/root/Library/Preferences/com.apple.airplay' 'forceAirPlay2NTP' -int 1 2>&1 || apf write; "
        + "o=$('/usr/bin/killall' 'cfprefsd' 2>&1) || case \"$o\" in *'No matching processes'*) ;; *) echo \"$o\"; apf restart ;; esac; "
        + "o=$('/usr/bin/killall' 'AirPlayXPCHelper' 2>&1) || case \"$o\" in *'No matching processes'*) ;; *) echo \"$o\"; apf restart ;; esac; "
        + "o=$('/usr/bin/killall' 'audiomxd' 2>&1) || case \"$o\" in *'No matching processes'*) ;; *) echo \"$o\"; apf restart ;; esac; "
        + "[ \"$('/usr/bin/defaults' read '/Library/Preferences/com.apple.airplay' 'forceAirPlay2NTP' 2>/dev/null)\" = 1 ] || apf verify; "
        + "[ \"$('/usr/bin/defaults' read '/var/root/Library/Preferences/com.apple.airplay' 'forceAirPlay2NTP' 2>/dev/null)\" = 1 ] || apf verify; "
        + "echo \"@@lovyanvpn-airplay=on\""
    check(airPlayShell(.system, on: true) == onCmd, "AirPlay: オンにするコマンドは固定の文字列 (絶対パスの defaults・killall、2 か所、3 つのヘルパー)", airPlayShell(.system, on: true))
    // オフ: 「項目が無い」は、無いと確認できたとき (apk が 0) だけ。defaults read の失敗を「無い」と読まない (V3R-2)
    let offCmd = "apf() { echo \"@@lovyanvpn-airplay=failed:$1\"; exit 0; }; "
        + "apk() { if [ -e \"$1.plist\" ]; then o=$('/usr/bin/plutil' -convert xml1 -o - \"$1.plist\" 2>&1) || { echo \"$o\"; apf read; }; "
        + "case \"$o\" in *'<plist version=\"1.0\">'?'<dict'*) ;; *) echo \"$1.plist: not a dictionary plist\"; apf read ;; esac; fi; "
        + "o=$('/usr/bin/defaults' export \"$1\" - 2>&1) || { echo \"$o\"; apf read; }; "
        + "case \"$o\" in *'<plist'*'</plist>'*) ;; *) echo \"$o\"; apf read ;; esac; "
        + "case \"$o\" in *'<key>forceAirPlay2NTP</key>'*) return 1 ;; esac; return 0; }; "
        + "apk '/Library/Preferences/com.apple.airplay' || { '/usr/bin/defaults' delete '/Library/Preferences/com.apple.airplay' 'forceAirPlay2NTP' 2>&1 || apf delete; }; "
        + "apk '/var/root/Library/Preferences/com.apple.airplay' || { '/usr/bin/defaults' delete '/var/root/Library/Preferences/com.apple.airplay' 'forceAirPlay2NTP' 2>&1 || apf delete; }; "
        + "o=$('/usr/bin/killall' 'cfprefsd' 2>&1) || case \"$o\" in *'No matching processes'*) ;; *) echo \"$o\"; apf restart ;; esac; "
        + "o=$('/usr/bin/killall' 'AirPlayXPCHelper' 2>&1) || case \"$o\" in *'No matching processes'*) ;; *) echo \"$o\"; apf restart ;; esac; "
        + "o=$('/usr/bin/killall' 'audiomxd' 2>&1) || case \"$o\" in *'No matching processes'*) ;; *) echo \"$o\"; apf restart ;; esac; "
        + "apk '/Library/Preferences/com.apple.airplay' || apf verify; "
        + "apk '/var/root/Library/Preferences/com.apple.airplay' || apf verify; "
        + "echo \"@@lovyanvpn-airplay=off\""
    check(airPlayShell(.system, on: false) == offCmd, "AirPlay: オフにするコマンドは固定の文字列", airPlayShell(.system, on: false))
    // 開始: lovyanvpnctl が失敗したら、その終了コードで終わり、設定には進まない
    let start = ctlShellCommand(path: defaultCtlPath, args: ["start"], then: airPlayShell(.system, on: true))
    check(start == "'/usr/local/lovyanvpn/bin/lovyanvpnctl' 'start' 2>&1 || exit $?; " + onCmd, "AirPlay: 開始のコマンド = lovyanvpnctl start が成功したら、続けて設定をオンにする", start)
    check(ctlShellCommand(path: defaultCtlPath, args: ["stop"], then: airPlayShell(.system, on: false)) == "'/usr/local/lovyanvpn/bin/lovyanvpnctl' 'stop' 2>&1 || exit $?; " + offCmd, "AirPlay: 停止のコマンド")
    // 標準入力のファイル: シェルの「< 名前」では開かない。実行する側で安全に開いて調べる固定のスクリプトに、名前・所有者・上限を
    // 1 つずつの単語として渡す (V3R-4)
    let stdinCmd = ctlShellCommand(path: "/x", args: ["add-profile", "a"], stdinFile: "/t m/p'q", stdinOwner: 501)
    check(stdinCmd == "'/bin/zsh' '-f' '-c' " + shellQuote(safeStdinScript) + " 'lovyanvpn-stdin' '/t m/p'\\''q' '501' '65536' '/x' 'add-profile' 'a' 2>&1", "標準入力のファイルは、1 つの単語として引用され、安全に開くスクリプトへ渡る", stdinCmd)
    check(!stdinCmd.contains(" < "), "標準入力のファイルを、シェルの入力リダイレクト (名前での開き直し) で渡さない", stdinCmd)
    check(safeStdinScript == "zmodload zsh/system zsh/stat 2>/dev/null || { print -r -- \"@@lovyanvpn-stdin=refused:module\"; exit 96 }; typeset -A st; "
          + "sysopen -r -o nofollow,nonblock -u fd -- $1 2>/dev/null || { print -r -- \"@@lovyanvpn-stdin=refused:open\"; exit 96 }; "
          + "zstat -H st -f $fd 2>/dev/null || { print -r -- \"@@lovyanvpn-stdin=refused:stat\"; exit 96 }; "
          + "(( (st[mode] & 8#170000) == 8#100000 )) || { print -r -- \"@@lovyanvpn-stdin=refused:type\"; exit 96 }; "
          + "(( st[uid] == $2 )) || { print -r -- \"@@lovyanvpn-stdin=refused:owner\"; exit 96 }; "
          + "(( st[nlink] == 1 )) || { print -r -- \"@@lovyanvpn-stdin=refused:links\"; exit 96 }; "
          + "(( st[size] <= $3 )) || { print -r -- \"@@lovyanvpn-stdin=refused:size\"; exit 96 }; "
          + "max=$3; shift 3; /usr/bin/head -c $(( max + 1 )) <&$fd | \"$@\"; exit $pipestatus[2]", "標準入力のファイルを安全に開くスクリプトは、固定の文字列 (symlink をたどらずに開き、開いた fd を調べ、同じ fd から上限つきで読む)", safeStdinScript)
    check(safeStdinRefusal("x\n@@lovyanvpn-stdin=refused:open (終了コード 96)") == "open" && safeStdinRefusal("@@lovyanvpn-stdin=refused:type\n") == "type" && safeStdinRefusal("ok") == nil && safeStdinRefusal("@@lovyanvpn-stdin=refused:") == nil, "標準入力のファイルを開けなかった理由の語の読み取り")
    for c in ["module", "open", "stat", "type", "owner", "links", "size", "other"] { check(!safeStdinProblem(c).isEmpty, "標準入力のファイルを開けなかった理由の文 (\(c))") }
    check(AirPlayTools.system == AirPlayTools(defaults: "/usr/bin/defaults", killall: "/usr/bin/killall", domains: ["/Library/Preferences/com.apple.airplay", "/var/root/Library/Preferences/com.apple.airplay"])
          && airPlayHelpers == ["cfprefsd", "AirPlayXPCHelper", "audiomxd"] && airPlayKey == "forceAirPlay2NTP", "AirPlay: 道具・書く場所・ヘルパー・項目名の固定値")
    // 結果の目印
    check(splitAirPlayMarker("始めた\n@@lovyanvpn-airplay=on") == ("始めた", .on), "AirPlay の目印: on")
    check(splitAirPlayMarker("止めた\n@@lovyanvpn-airplay=off\n") == ("止めた", .off), "AirPlay の目印: off (末尾の改行つき)")
    check(splitAirPlayMarker("始めた\nsome error\n@@lovyanvpn-airplay=failed:write") == ("始めた\nsome error", .failed("write")), "AirPlay の目印: 失敗の段階")
    check(splitAirPlayMarker("始めた").outcome == .missing && splitAirPlayMarker("").outcome == .missing && splitAirPlayMarker("始めた").text == "始めた", "AirPlay の目印: 無ければ「結果を確認できない」(成功と読まない)")
    check(splitAirPlayMarker("@@lovyanvpn-airplay=on\n始めた").outcome == .missing, "AirPlay の目印: 最後の行だけを読む (lovyanvpnctl の出力に紛れた行を、結果と読まない)")
    check(splitAirPlayMarker("x\n@@lovyanvpn-airplay=").outcome == .missing && splitAirPlayMarker("x\n@@lovyanvpn-airplay=ON").outcome == .missing && splitAirPlayMarker("x\n@@lovyanvpn-airplay=failed:").outcome == .missing, "AirPlay の目印: 知らない値は「結果を確認できない」")
    check(splitAirPlayMarker("@@lovyanvpn-airplay=on") == ("", .on), "AirPlay の目印: 目印だけの出力")
    for o in [AirPlayOutcome.failed("write"), .failed("read"), .failed("delete"), .failed("restart"), .failed("verify"), .failed("other"), .missing] { check(!o.problem.isEmpty, "AirPlay: 失敗の内容の文 (\(o))") }
    check(AirPlayOutcome.on.problem.isEmpty && AirPlayOutcome.off.problem.isEmpty, "AirPlay: 成功には、失敗の内容が無い")
}

// ---------------------------------------------------------------- AirPlay 連動: 今の設定値の読み取りと、ずれの判定

func plist(_ obj: Any, _ format: PropertyListSerialization.PropertyListFormat = .xml) -> StatusSource {
    .data(try! PropertyListSerialization.data(fromPropertyList: obj, format: format, options: 0))
}
func apUnknown(_ s: AirPlaySetting) -> Bool { if case .unknown = s { return true } else { return false } }
do {
    check(airPlaySetting(plist(["forceAirPlay2NTP": true])) == .on && airPlaySetting(plist(["forceAirPlay2NTP": 1])) == .on && airPlaySetting(plist(["forceAirPlay2NTP": 1], .binary)) == .on, "AirPlay の設定値: 真・1 (XML とバイナリの形式) → オン")
    check(airPlaySetting(plist(["forceAirPlay2NTP": "1"])) == .on && airPlaySetting(plist(["forceAirPlay2NTP": "YES"])) == .on && airPlaySetting(plist(["forceAirPlay2NTP": "true"])) == .on, "AirPlay の設定値: 文字列の 1・YES・true → オン (型を付けずに書いた場合)")
    check(airPlaySetting(plist(["forceAirPlay2NTP": false])) == .off && airPlaySetting(plist(["forceAirPlay2NTP": 0])) == .off && airPlaySetting(plist(["forceAirPlay2NTP": "0"])) == .off && airPlaySetting(plist(["forceAirPlay2NTP": "NO"])) == .off, "AirPlay の設定値: 偽・0 → オフ")
    check(airPlaySetting(plist(["other": 1])) == .off && airPlaySetting(plist([String: Any]())) == .off && airPlaySetting(.missing) == .off, "AirPlay の設定値: 項目が無い・ファイルが無い → オフ")
    check(airPlaySetting(plist(["forceairplay2ntp": 1])) == .off, "AirPlay の設定値: 項目名は大文字と小文字を区別する")
    for (name, src) in [("読めないファイル", StatusSource.unreadable("Permission denied")), ("壊れた内容", .data(Data("<?xml garbage".utf8))), ("空のファイル", .data(Data())),
                        ("辞書でない", plist(["a", "b"])), ("値が文字列の maybe", plist(["forceAirPlay2NTP": "maybe"])), ("値が配列", plist(["forceAirPlay2NTP": [1]])), ("値が日付", plist(["forceAirPlay2NTP": Date()]))] {
        check(apUnknown(airPlaySetting(src)), "AirPlay の設定値: \(name) → 確認できない (オフと読まない)", "\(airPlaySetting(src))")
    }
    let dir = tmp.appendingPathComponent("airplay-read")
    try! FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    let f = dir.appendingPathComponent("com.apple.airplay.plist").path
    check(readAirPlaySetting(path: f) == .off, "AirPlay の設定値: 無いファイルを読む → オフ")
    try! PropertyListSerialization.data(fromPropertyList: ["forceAirPlay2NTP": 1], format: .binary, options: 0).write(to: URL(fileURLWithPath: f))
    check(readAirPlaySetting(path: f) == .on, "AirPlay の設定値: 実際のファイルを読む → オン")
    chmod(f, 0)
    check(apUnknown(readAirPlaySetting(path: f)), "AirPlay の設定値: 権限で読めないファイル → 確認できない")
    chmod(f, 0o600)
    check(apUnknown(readAirPlaySetting(path: dir.path)), "AirPlay の設定値: ディレクトリ → 確認できない")

    // ずれの判定: 動いている = 新しい running (接続中・未接続)、停止 = 停止の記録。状態を確認できない間は判定しない
    let m: [(Health, AirPlaySetting, Bool, Bool?)] = [
        (.connected, .on, false, nil), (.noLink, .on, false, nil), (.stopped, .off, false, nil),
        (.connected, .off, true, true), (.noLink, .off, true, true), (.stopped, .on, true, false),
        (.unknown, .on, false, nil), (.unknown, .off, false, nil),
        (.connected, .unknown("x"), false, nil), (.stopped, .unknown("x"), false, nil), (.unknown, .unknown("x"), false, nil),
    ]
    // 判定の入力は、公開状態 (書かれた時刻つき)・判定する時刻・このアプリからの操作の履歴。ここは、書かれて 1 秒後に判定し、
    // 操作の履歴が無い場合 (時刻と履歴を使う場合は、下の V3R-3)
    let evOf: [Health: Evaluation] = [
        .connected: evaluate(profiled(), now: at(1)), .noLink: evaluate(profiled(["established": false]), now: at(1)),
        .stopped: evaluate(profiled(["state": "stopped"]), now: at(1)), .unknown: evaluate(profiled(), now: at(120)),
    ]
    for (h, ev) in evOf { check(ev.health == h, "準備: \(h.rawValue) の公開状態") }
    for (h, s, mismatch, sync) in m {
        let l = airPlayLink(evOf[h]!, setting: s, now: at(1))
        check(l.mismatch == mismatch && l.syncTo == sync && !l.text.isEmpty && l.text.contains("不一致") == mismatch, "AirPlay のずれ: トンネル \(h.rawValue)・設定 \(s) → 不一致 \(mismatch)・同期 \(String(describing: sync))", "\(l)")
    }
    check(airPlayLink(evOf[.unknown]!, setting: .on, now: at(120)).text.contains("判定しない") && airPlayLink(evOf[.connected]!, setting: .unknown("理由"), now: at(1)).text.contains("確認できない (理由)"), "AirPlay のずれ: 確認できないものは、そう出す")
}

// V3R-3: 同期の向きを決めるのは、「今の状態」と言える公開状態だけ。古い停止の記録と、このアプリからの開始より前に書かれた
// 停止の記録では、待ち (15 秒) が過ぎても向きを決めない
do {
    let stopped = { (now: TimeInterval) in evaluate(profiled(["state": "stopped"]), now: at(now)) }   // 書かれたのは sampleTime
    let running = { (now: TimeInterval) in evaluate(profiled(), now: at(now)) }
    func none(_ l: AirPlayLink) -> Bool { !l.mismatch && l.syncTo == nil && !l.text.contains("不一致") }
    // 停止の記録の新しさ (running と同じ基準: 20 秒)
    check(airPlayLink(stopped(19.5), setting: .on, now: at(19.5)).syncTo == false, "V3R-3: 新しい停止の記録 (19.5 秒前) で設定オン → 削除する同期を出す")
    for (name, age) in [("20.5 秒前", 20.5), ("1 時間前", 3600.0), ("1 日前", 86400.0)] {
        let l = airPlayLink(stopped(age), setting: .on, now: at(age))
        check(stopped(age).health == .stopped && none(l) && l.text.contains("現在は確認できない") && l.text.contains("設定はオン"), "V3R-3: \(name)の停止の記録で設定オン → 削除する向きを出さない (「現在は確認できない」)", l.text)
    }
    // 読んだあと、判定までに時間が過ぎた場合も、判定する時刻で数える
    check(none(airPlayLink(stopped(1), setting: .on, now: at(60))), "V3R-3: 新しさは、判定する時刻 (now) で数える")
    check(none(airPlayLink(stopped(1), setting: .on, now: at(-30))), "V3R-3: 判定する時刻より先に書かれた停止の記録では、向きを出さない")
    check(none(airPlayLink(evaluate(profiled(["state": "stopped", "interval_sec": 1e308]), now: at(1)), setting: .on, now: at(1))), "V3R-3: 書く間隔が範囲外の停止の記録では、新しいと読まない")
    check(airPlayLink(stopped(86400), setting: .off, now: at(86400)).text.hasPrefix("オフ ("), "V3R-3: 古い停止の記録で設定も無い → 合わせるものが無いので、従来どおりの表示")
    // このアプリからの開始・再起動より前に書かれた停止の記録
    for action in [CtlAction.start, .restart] {
        var ops = TunnelOps()
        ops.record(action, at: at(2))   // 停止の記録 (sampleTime) のあとに、開始が成功した
        let soon = airPlayLink(stopped(5), setting: .on, now: at(5), ops: ops)
        check(none(soon) && soon.text.contains("待っている"), "V3R-3: \(action.title)の直後 (3 秒後) の、前からの停止の記録 → 待つ (削除する向きを出さない)", soon.text)
        for after in [17.5, 19.5] {   // 待ち (15 秒) は過ぎたが、停止の記録は、まだ「新しい」範囲
            let l = airPlayLink(stopped(after), setting: .on, now: at(after), ops: ops)
            check(none(l) && l.text.contains("現在は確認できない") && !l.text.contains("待っている"), "V3R-3: \(action.title)から \(after - 2) 秒 (待ちの 15 秒を過ぎた)・前からの停止の記録 → 削除する同期を出し直さない", l.text)
        }
        check(none(airPlayLink(stopped(3600), setting: .on, now: at(3600), ops: ops)), "V3R-3: \(action.title)から 1 時間後も、前からの停止の記録では向きを出さない")
        let offSide = airPlayLink(stopped(17.5), setting: .off, now: at(17.5), ops: ops)
        check(none(offSide) && offSide.text.contains("現在は確認できない"), "V3R-3: \(action.title)より前の停止の記録は、設定が無くても「一致」と言わない", offSide.text)
        check(airPlayLink(stopped(5), setting: .on, now: at(5), ops: ops, settle: 0).text.contains("現在は確認できない"), "V3R-3: 待ちの長さを 0 にしても、向きは出ない (待ちの終わりは、状態の確認の代わりにならない)")
        // 開始のあとに書かれた停止の記録 (開始したが、すぐ止まった) は、今の状態として読む
        var early = TunnelOps()
        early.record(action, at: at(-3))
        check(airPlayLink(stopped(1), setting: .on, now: at(1), ops: early).syncTo == false, "V3R-3: \(action.title)より後に書かれた新しい停止の記録 → 削除する同期を出す")
        // 開始のあとの running は、開始より前に書かれたものでも「動いている」と読む (向きは、設定を書く側)
        check(airPlayLink(running(5), setting: .off, now: at(5), ops: ops).syncTo == true && airPlayLink(running(5), setting: .on, now: at(5), ops: ops).text.hasPrefix("オン ("), "V3R-3: \(action.title)のあとの running は、そのまま読む")
    }
    // 停止より前に書かれた running (停止の直後。公開側が、まだ前の内容)
    var stopOps = TunnelOps()
    stopOps.record(.stop, at: at(2))
    let s1 = airPlayLink(running(5), setting: .off, now: at(5), ops: stopOps)
    check(none(s1) && s1.text.contains("待っている"), "V3R-3: 停止の直後の、前からの running → 待つ (オンにする向きを出さない)", s1.text)
    let s2 = airPlayLink(running(18), setting: .off, now: at(18), ops: stopOps)
    check(running(18).health == .connected && none(s2) && s2.text.contains("現在は確認できない"), "V3R-3: 停止から 16 秒 (待ちを過ぎた)・前からの running → オンにする同期を出さない", s2.text)
    check(airPlayLink(stopped(5), setting: .on, now: at(5), ops: stopOps).syncTo == false, "V3R-3: 停止のあとの新しい停止の記録は、そのまま読む (停止は成功・設定の削除は失敗、の場合に同期を出す)")
    // 履歴は、種類ごとに最後の成功だけを持つ
    var both = TunnelOps()
    both.record(.start, at: at(-9)); both.record(.stop, at: at(-5)); both.record(.restart, at: at(2))
    check(both.lastUp == at(2) && both.lastStop == at(-5) && none(airPlayLink(stopped(18), setting: .on, now: at(18), ops: both)), "V3R-3: 操作の履歴は、開始・再起動と停止を別に、最後の成功の時刻で持つ")
}

// ---------------------------------------------------------------- AirPlay 連動: 実行 (代役の defaults・killall)

let apDir = tmp.appendingPathComponent("ap dir 'q'")
try! FileManager.default.createDirectory(at: apDir, withIntermediateDirectories: true)
let apLog = apDir.appendingPathComponent("calls.log").path
let apCtl = apDir.appendingPathComponent("lovyanvpnctl").path
/// 代役の defaults: 「場所.val」のファイルを値の置き場にする。fail-write・fail-delete・ignore-write のファイルで失敗を起こす
let apDefaults = apDir.appendingPathComponent("defaults").path
let apKillall = apDir.appendingPathComponent("killall").path
let apDomains = [apDir.appendingPathComponent("sys dom").path, apDir.appendingPathComponent("root dom").path]
func apFlag(_ name: String, _ on: Bool) {
    let p = apDir.appendingPathComponent(name).path
    if on { FileManager.default.createFile(atPath: p, contents: nil) } else { try? FileManager.default.removeItem(atPath: p) }
}
do {
    let d = shellQuote(apDir.path)
    let ctl = "#!/bin/bash\necho \"ctl $*\" >> \(shellQuote(apLog))\n[ -e \(d)/fail-ctl ] && { echo \"lovyanvpnctl: ロードできない\" >&2; exit 1; }\necho \"ctl-ok $1\"\necho \"@@lovyanvpn-airplay=on\"\nexit 0\n"
    let defaults = """
    #!/bin/bash
    echo "defaults $*" >> \(shellQuote(apLog))
    v="$2.val"
    case "$1" in
      write) [ -e \(d)/fail-write ] && { echo "defaults: Could not write domain" >&2; exit 1; }; [ -e \(d)/ignore-write ] && exit 0; [ "$3 $4 $5" = "forceAirPlay2NTP -int 1" ] || exit 9; echo 1 > "$v" ;;
      read) [ -e \(d)/fail-read ] && { echo "Could not read domain: I/O failure" >&2; exit 2; }; [ -f "$v" ] || { echo "The domain/default pair does not exist" >&2; exit 1; }; /bin/cat "$v" ;;
      export) [ -e \(d)/fail-read ] && { echo "Could not read domain: I/O failure" >&2; exit 2; }
              [ -e \(d)/fail-read-after-kill ] && /usr/bin/grep -q killall \(shellQuote(apLog)) && { echo "Could not read domain: I/O failure (after)" >&2; exit 2; }
              [ -e \(d)/export-garbage ] && { echo "not a property list"; exit 0; }
              echo '<?xml version="1.0" encoding="UTF-8"?>'; echo '<plist version="1.0">'
              if [ -f "$v" ]; then echo '<dict>'; echo '	<key>forceAirPlay2NTP</key>'; echo "	<integer>$(/bin/cat "$v")</integer>"; echo '</dict>'; else echo '<dict/>'; fi
              echo '</plist>' ;;
      delete) [ -e \(d)/fail-delete ] && { echo "defaults: cannot delete" >&2; exit 1; }; [ -e \(d)/ignore-delete ] && exit 0; [ -f "$v" ] || exit 1; /bin/rm "$v" ;;
      *) exit 9 ;;
    esac
    exit 0
    """
    let killall = """
    #!/bin/bash
    echo "killall $*" >> \(shellQuote(apLog))
    [ -e \(d)/kill-none ] && { echo "No matching processes were found" >&2; exit 1; }
    [ -e \(d)/kill-fail ] && { echo "killall: Operation not permitted" >&2; exit 1; }
    exit 0
    """
    for (p, body) in [(apCtl, ctl), (apDefaults, defaults), (apKillall, killall)] {
        FileManager.default.createFile(atPath: p, contents: Data(body.utf8))
        chmod(p, 0o755)
    }
}
func apCalls() -> [String] { ((try? String(contentsOfFile: apLog, encoding: .utf8)) ?? "").split(separator: "\n").map(String.init) }
func apReset(on: Bool) {
    try? FileManager.default.removeItem(atPath: apLog)
    for f in ["fail-ctl", "fail-write", "fail-delete", "ignore-write", "ignore-delete", "kill-none", "kill-fail", "fail-read", "fail-read-after-kill", "export-garbage"] { apFlag(f, false) }
    for dom in apDomains {
        try? FileManager.default.removeItem(atPath: dom + ".plist")
        if on { try! "1\n".write(toFile: dom + ".val", atomically: true, encoding: .utf8) } else { try? FileManager.default.removeItem(atPath: dom + ".val") }
    }
}
func apIsOn() -> [Bool] { apDomains.map { FileManager.default.fileExists(atPath: $0 + ".val") } }
let apTools = AirPlayTools(defaults: apDefaults, killall: apKillall, domains: apDomains)
let apKills = ["killall cfprefsd", "killall AirPlayXPCHelper", "killall audiomxd"]
for mode in [CtlMode.direct, CtlMode.script] {
    let r = CtlRunner(path: apCtl, mode: mode, airplay: apTools)
    // 開始・再起動: lovyanvpnctl → 2 か所へ書く → ヘルパー 3 つ → 読み直し
    for action in [CtlAction.start, .restart] {
        apReset(on: false)
        let s = r.run(action)
        check(s.ok && s.airplay == .on && apIsOn() == [true, true], "[\(mode)] \(action.title): lovyanvpnctl の成功のあと、設定を 2 か所ともオンにする", "\(s) \(apCalls())")
        check(s.output == "ctl-ok \(action.rawValue)\n@@lovyanvpn-airplay=on", "[\(mode)] \(action.title): 結果の目印の行は出力から除く (lovyanvpnctl の出力に紛れた同じ形の行は、残す)", s.output)
        check(apCalls() == ["ctl \(action.rawValue)", "defaults write \(apDomains[0]) forceAirPlay2NTP -int 1", "defaults write \(apDomains[1]) forceAirPlay2NTP -int 1"] + apKills
              + ["defaults read \(apDomains[0]) forceAirPlay2NTP", "defaults read \(apDomains[1]) forceAirPlay2NTP"], "[\(mode)] \(action.title): 実行の順 (lovyanvpnctl → 書く → ヘルパーの再起動 → 読み直し)", "\(apCalls())")
    }
    // 停止: lovyanvpnctl → 2 か所から削除 → ヘルパー 3 つ → 読み直し
    apReset(on: true)
    let p = r.run(.stop)
    check(p.ok && p.airplay == .off && apIsOn() == [false, false], "[\(mode)] 停止: lovyanvpnctl の成功のあと、設定を 2 か所とも削除する", "\(p) \(apCalls())")
    check(apCalls().first == "ctl stop" && apCalls().filter { $0.hasPrefix("defaults delete") }.count == 2 && apCalls().filter { $0.hasPrefix("killall") } == apKills, "[\(mode)] 停止: 実行の順", "\(apCalls())")
    // 停止 (設定が元から無い): 削除を呼ばず、成功
    apReset(on: false)
    let p2 = r.run(.stop)
    check(p2.ok && p2.airplay == .off && !apCalls().contains { $0.hasPrefix("defaults delete") } && apCalls().filter { $0.hasPrefix("killall") } == apKills, "[\(mode)] 停止 (設定が元から無い): 削除は呼ばずに成功", "\(apCalls())")
    // 片方だけ在る状態からも、両方が無い状態にする
    apReset(on: true)
    try! FileManager.default.removeItem(atPath: apDomains[0] + ".val")
    check(r.run(.stop).airplay == .off && apIsOn() == [false, false], "[\(mode)] 停止 (片方だけ設定が在る): 両方とも無い状態にする")
    // lovyanvpnctl が失敗したら、設定には触れない
    for action in CtlAction.allCases {
        apReset(on: action == .stop)
        apFlag("fail-ctl", true)
        let f = r.run(action)
        check(!f.ok && !f.cancelled && f.airplay == nil && f.output.contains("ロードできない") && apCalls() == ["ctl \(action.rawValue)"] && apIsOn() == [action == .stop, action == .stop],
              "[\(mode)] \(action.title)の失敗: lovyanvpnctl の理由を出し、設定とヘルパーには触れない", "\(f) \(apCalls())")
    }
    // 部分失敗: lovyanvpnctl は成功、設定は失敗 → ok のまま、設定の失敗を結果に入れる (成功として黙って流さない)
    apReset(on: false); apFlag("fail-write", true)
    let w = r.run(.start)
    check(w.ok && w.airplay == .failed("write") && w.output.contains("ctl-ok start") && w.output.contains("Could not write domain") && !apCalls().contains { $0.hasPrefix("killall") } && apIsOn() == [false, false],
          "[\(mode)] 開始は成功・設定を書けない: 失敗の段階と理由を結果に入れ、ヘルパーは再起動しない", "\(w) \(apCalls())")
    apReset(on: true); apFlag("fail-delete", true)
    let dl = r.run(.stop)
    check(dl.ok && dl.airplay == .failed("delete") && dl.output.contains("cannot delete"), "[\(mode)] 停止は成功・設定を削除できない: 失敗を結果に入れる", "\(dl)")
    apReset(on: false); apFlag("kill-fail", true)
    let kf = r.run(.start)
    check(kf.ok && kf.airplay == .failed("restart") && kf.output.contains("Operation not permitted") && apCalls().filter { $0.hasPrefix("killall") } == ["killall cfprefsd"], "[\(mode)] ヘルパーを再起動できない: 失敗を結果に入れる", "\(kf) \(apCalls())")
    apReset(on: false); apFlag("kill-none", true)
    let kn = r.run(.start)
    check(kn.ok && kn.airplay == .on && !kn.output.contains("No matching") && apCalls().filter { $0.hasPrefix("killall") } == apKills, "[\(mode)] 動いていないヘルパー (No matching processes) は、失敗にしない", "\(kn) \(apCalls())")
    apReset(on: false); apFlag("ignore-write", true)
    let vf = r.run(.start)
    check(vf.ok && vf.airplay == .failed("verify"), "[\(mode)] 書いたはずの値が読み直しで出ない: 失敗を結果に入れる (成功と報告しない)", "\(vf)")
    apReset(on: true); apFlag("ignore-delete", true)
    check(r.run(.stop).airplay == .failed("verify"), "[\(mode)] 削除したはずの項目が読み直しで残っている: 失敗を結果に入れる")
    // V3R-2: 設定を読めないことを「項目が無い」と読まない。停止に続く経路と、同期だけの経路の両方で、成功の目印を出さない
    for (name, flag, wantOut) in [("読み取りが失敗する (I/O の失敗)", "fail-read", "Could not read domain: I/O failure"), ("書き出しの内容が plist でない", "export-garbage", "not a property list")] {
        for on in [true, false] {   // 項目が在る場合も、無い場合も
            apReset(on: on); apFlag(flag, true)
            let st = r.run(.stop)
            check(st.ok && st.airplay == .failed("read") && st.airplay != .off && st.output.contains("ctl-ok stop") && st.output.contains(wantOut), "[\(mode)] V3R-2 停止に続く経路・\(name) (項目\(on ? "あり" : "なし")): 段階 read の失敗と理由を返す (オフにした、と言わない)", "\(st)")
            check(!apCalls().contains { $0.hasPrefix("defaults delete") || $0.hasPrefix("killall") } && apIsOn() == [on, on], "[\(mode)] V3R-2 停止に続く経路・\(name) (項目\(on ? "あり" : "なし")): 削除もヘルパーの再起動もしない", "\(apCalls())")
            apReset(on: on); apFlag(flag, true)
            let sy = r.syncAirPlay(on: false)
            check(!sy.ok && !sy.cancelled && sy.airplay == .failed("read") && sy.output.contains(wantOut) && !apCalls().contains { $0.hasPrefix("ctl") }, "[\(mode)] V3R-2 同期だけの経路・\(name) (項目\(on ? "あり" : "なし")): 失敗として返し、理由を捨てない", "\(sy)")
        }
    }
    // 削除とヘルパーの再起動のあとの確認で読めない: 「削除を確かめた」と言わない
    apReset(on: true); apFlag("fail-read-after-kill", true)
    let ra = r.run(.stop)
    check(ra.ok && ra.airplay == .failed("read") && ra.output.contains("I/O failure (after)") && apCalls().filter { $0.hasPrefix("killall") } == apKills, "[\(mode)] V3R-2 削除したあとの確認で読めない: 段階 read の失敗 (成功の目印を出さない)", "\(ra)")
    apReset(on: true); apFlag("fail-read-after-kill", true)
    let rs = r.syncAirPlay(on: false)
    check(!rs.ok && rs.airplay == .failed("read"), "[\(mode)] V3R-2 同期だけの経路: 削除したあとの確認で読めなければ失敗", "\(rs)")
    // 設定のファイルが在るのに形式が正しくない (defaults は、これを「空の場所」として返す) → 無いとは読まない
    // (裸の文字列・配列は、plist としては読めるが、設定の置き場の形 = 辞書ではない)
    for (name, content) in [("壊れた XML", Data("<?xml garbage".utf8)), ("途中で切れたバイナリ", Data("bplist00\u{01}\u{02}".utf8)), ("裸の文字列", Data("garbage".utf8)),
                            ("辞書でない (配列)", try! PropertyListSerialization.data(fromPropertyList: ["a"], format: .binary, options: 0)), ("空のファイル", Data())] {
        for on in [true, false] {
            apReset(on: on)
            try! content.write(to: URL(fileURLWithPath: apDomains[1] + ".plist"))
            let bad = r.syncAirPlay(on: false)
            check(!bad.ok && bad.airplay == .failed("read") && !bad.output.isEmpty && !apCalls().contains { $0.hasPrefix("killall") }, "[\(mode)] V3R-2 設定のファイルの形式が正しくない (\(name)・代役の項目\(on ? "あり" : "なし")): 「無い」と読まずに、段階 read の失敗", "\(bad)")
        }
    }
    apReset(on: false)
    try! PropertyListSerialization.data(fromPropertyList: ["other": 1], format: .binary, options: 0).write(to: URL(fileURLWithPath: apDomains[1] + ".plist"))
    let good = r.syncAirPlay(on: false)
    check(good.ok && good.airplay == .off, "[\(mode)] V3R-2 設定のファイルが正しい形式 (バイナリ) で、項目が無い → 無いと確認できたので成功", "\(good)")
    // 無いと確認できた場合の実行の順: 書き出し (確認) → ヘルパー → 書き出し (確認)。read の失敗には頼らない
    apReset(on: false)
    _ = r.syncAirPlay(on: false)
    check(apCalls() == ["defaults export \(apDomains[0]) -", "defaults export \(apDomains[1]) -"] + apKills + ["defaults export \(apDomains[0]) -", "defaults export \(apDomains[1]) -"], "[\(mode)] V3R-2 項目が無いと確認できた場合の実行の順 (削除は呼ばない)", "\(apCalls())")
    // 同期: lovyanvpnctl は呼ばず、設定だけを合わせる
    apReset(on: false)
    let so = r.syncAirPlay(on: true)
    check(so.ok && so.airplay == .on && so.output.isEmpty && apIsOn() == [true, true] && !apCalls().contains { $0.hasPrefix("ctl") } && apCalls().filter { $0.hasPrefix("killall") } == apKills, "[\(mode)] 同期 (オンにする): lovyanvpnctl を呼ばずに、設定だけを書く", "\(so) \(apCalls())")
    let sf = r.syncAirPlay(on: false)
    check(sf.ok && sf.airplay == .off && apIsOn() == [false, false] && !apCalls().contains { $0.hasPrefix("ctl") }, "[\(mode)] 同期 (削除する): lovyanvpnctl を呼ばずに、設定だけを消す", "\(sf)")
    apReset(on: false); apFlag("fail-write", true)
    let sx = r.syncAirPlay(on: true)
    check(!sx.ok && !sx.cancelled && sx.airplay == .failed("write") && sx.output.contains("Could not write domain"), "[\(mode)] 同期の失敗: 失敗として返す", "\(sx)")
    // 設定の書き換えは、開始・停止・再起動と同期だけ。ほかの操作は、設定にもヘルパーにも触れない
    apReset(on: false)
    _ = r.log(lines: 3); _ = r.apply(.listen(goodPort)); _ = r.profile(.switchTo(pname("office"))); _ = r.addProfile(pname("office"), json: "{}", tempRoot: tmp.path)
    check(!apCalls().contains { $0.hasPrefix("defaults") || $0.hasPrefix("killall") } && apCalls().count == 4, "[\(mode)] 記録・設定の適用・プロファイルの操作は、AirPlay の設定に触れない", "\(apCalls())")
}
do {
    // 連動なしの実行 (試験用の起動の既定): lovyanvpnctl だけを実行し、目印も読まない
    apReset(on: false)
    let plain = CtlRunner(path: apCtl, mode: .direct)
    let s = plain.run(.start)
    check(plain.airplay == nil && s.ok && s.airplay == nil && s.output.hasSuffix("@@lovyanvpn-airplay=on") && apCalls() == ["ctl start"], "連動なしの実行: lovyanvpnctl だけを実行する (出力は、そのまま)", "\(s) \(apCalls())")
    let sy = plain.syncAirPlay(on: true)
    check(!sy.ok && sy.output.hasPrefix("実行しない: ") && apCalls() == ["ctl start"], "連動なしの実行: 同期は実行しない")
    check(CtlRunner().airplay == .system && CtlRunner(mode: .admin).airplay == .system && CtlRunner(path: "/x", mode: .script).airplay == nil, "製品の実行 (admin) は、固定の道具で連動する。試験用の実行は、指定しなければ連動しない")
    // root では、固定の道具でなければ実行しない (検査の前に断る)。管理者の確認も出さない
    try? FileManager.default.removeItem(atPath: apLog)
    let adminFake = CtlRunner(path: apCtl, mode: .admin, airplay: apTools)
    let a = adminFake.run(.start), b = adminFake.syncAirPlay(on: true)
    check(!a.ok && a.output.contains("固定のものでない") && !b.ok && b.output.contains("固定のものでない") && apCalls().isEmpty, "[admin] 固定でない AirPlay の道具では、開始も同期も実行しない", "\(a) \(b)")
    let adminReal = CtlRunner(path: apCtl, mode: .admin).run(.stop)
    check(!adminReal.ok && adminReal.output.hasPrefix("実行しない: ") && apCalls().isEmpty, "[admin] 連動つきの停止も、経路の検査に通らない lovyanvpnctl は実行しない", "\(adminReal)")
    // 試験用の実行では、実物の設定とヘルパーに触れない
    for (name, t) in [("実物の道具一式", AirPlayTools.system), ("実物の defaults", AirPlayTools(defaults: "/usr/bin/defaults", killall: apKillall, domains: apDomains)),
                      ("実物の killall", AirPlayTools(defaults: apDefaults, killall: "/usr/bin/killall", domains: apDomains)), ("実物の場所", AirPlayTools(defaults: apDefaults, killall: apKillall, domains: [apDomains[0], AirPlayTools.system.domains[1]]))] {
        for mode in [CtlMode.direct, CtlMode.script] {
            let r = CtlRunner(path: apCtl, mode: mode, airplay: t)
            let x = r.run(.start), y = r.syncAirPlay(on: false)
            check(!x.ok && x.output.contains("実物の AirPlay") && !y.ok && y.output.contains("実物の AirPlay") && apCalls().isEmpty, "[\(mode)] 試験用の実行に\(name)を渡しても、実行しない", "\(x)")
        }
    }
}

// ---------------------------------------------------------------- V3R-1: 保存済みの値・編集の内容と、プロファイルの結び付け

do {
    let onA = { (edits: [String: Any?], now: TimeInterval) -> Evaluation in
        var e: [String: Any?] = ["profile": "a", "profiles": ["a", "b"], "endpoints": ["a.example:1"]]
        for (k, v) in edits { e[k] = v }
        return evaluate(profiled(e), now: at(now))
    }
    let onB = { (now: TimeInterval) in evaluate(profiled(["profile": "b", "profiles": ["a", "b"], "endpoints": ["b.example:2"]]), now: at(now)) }
    let hosts = { (e: EditStart?) in (e?.rows ?? []).map { "\($0.host):\($0.port)" } }
    check(publishedProfile(onA([:], 1)) == "a" && publishedProfile(onA([:], 120)) == "a" && publishedProfile(evaluate(.missing, now: at(1))) == nil
          && publishedProfile(onA(["profile": nil], 1)) == nil && publishedProfile(onA(["profile": 5], 1)) == nil && publishedProfile(onA(["profile": "Bad Name"], 1)) == nil,
          "V3R-1: 公開状態のプロファイルの名前 (無い・型違い・規則に合わない名前は nil)")
    check(PendingSettings().editStart(onA([:], 1))?.profile == "a" && PendingSettings().editStart(onB(1))?.profile == "b" && PendingSettings().editStart(evaluate(initiator(), now: at(1)))?.profile == nil,
          "V3R-1: 編集の内容は、始めた時点の公開状態のプロファイルに結び付く (項目が無ければ nil)")
    // A で適用して未反映 → 編集の元にするのは、今も A のときだけ
    var p = PendingSettings()
    p.recordApplied(endpointsSetting("saved-a.example:1"), profile: "a")
    check(p.profile == "a" && p.editStart(onA([:], 1))?.basis == .saved && hosts(p.editStart(onA([:], 1))) == ["saved-a.example:1"], "V3R-1: 同じプロファイルの保存済みの値は、編集の元にする (AVR-1 は従来どおり)")
    check(p.note(onA([:], 1)) == "保存済みで、まだ反映されていないプロファイル a の接続先: saved-a.example:1。再起動すると反映されます。", "V3R-1: 未反映の案内に、プロファイルの名前を出す", p.note(onA([:], 1)))
    // 公開状態が B を示している (古い内容で、観測には使えない) → A の保存済みの値を、編集の元にしない
    let staleB = onB(120)
    let s = p.editStart(staleB)
    check(!reflectionObservable(staleB) && s?.basis == .published && hosts(s) == ["b.example:2"] && s?.profile == "b" && p.saved != nil, "V3R-1: 別のプロファイルの保存済みの値を、編集の元にしない (公開状態が古くても)", "\(String(describing: s))")
    check(p.editStart(onA(["profile": nil], 1))?.basis == .published, "V3R-1: プロファイルの名前を読めない公開状態では、名前つきの保存済みの値を元にしない")
    // 新しい running が B を示した → 捨てる (一致していても反映とは言わず、違っていても未反映とは言わない)
    var q = p
    check(q.observe(onB(1)) && q.saved == nil && q.profile == nil && q.note(onB(1)).isEmpty && q.editStart(onB(1))?.basis == .published, "V3R-1: 新しい running が別のプロファイルを示したら、保存済みの値を捨てる")
    var q2 = p
    let sameValueOnB = evaluate(profiled(["profile": "b", "endpoints": ["saved-a.example:1"]]), now: at(1))
    check(q2.observe(sameValueOnB) && q2.saved == nil, "V3R-1: 別のプロファイルの公開値が、たまたま同じ値でも、捨てるだけ (プロファイル a の反映とは扱わない)")
    var q3 = p
    check(!q3.observe(staleB) && q3.saved != nil && !q3.observe(evaluate(profiled(["profile": "b", "state": "stopped"]), now: at(1))) && q3.saved != nil, "V3R-1: 古い状態・停止の記録が別のプロファイルを示しても、それだけでは捨てない (観測に使えない)")
    // このアプリからの切り替えが成功した → 捨てる (切り替え先の名前が同じでも)
    var w = p
    w.profileSwitched()
    check(w.saved == nil && w.profile == nil && w.editStart(onA([:], 1))?.basis == .published && w.note(onA([:], 1)).isEmpty, "V3R-1: 切り替えが成功したら、保存済みの値を捨てる (編集の元にも、案内にも使わない)")
    // 同じプロファイルでの反映の確認は、従来どおり
    var ok = p
    check(ok.observe(onA(["endpoints": ["saved-a.example:1"]], 1)) && ok.saved == nil && ok.profile == nil, "V3R-1: 同じプロファイルで一致を観測 → 解消 (従来どおり)")
    // プロファイルの項目が無い (古いサービス): 名前は無い同士で一致する
    var legacy = PendingSettings()
    legacy.recordApplied(endpointsSetting("x.example:1"))
    check(legacy.profile == nil && legacy.editStart(evaluate(initiator(), now: at(1)))?.basis == .saved && legacy.editStart(onA([:], 1))?.basis == .published, "V3R-1: 名前なしで保存した値は、プロファイルの項目が無い状態でだけ元にする")
    // 待ち受けポートも同じ扱い
    let lOn = { (name: String, raw: String, now: TimeInterval) in evaluate(responder(["version": "stage1-15", "profile": name, "profiles": ["a", "b"], "listen": raw]), now: at(now)) }
    var l = PendingSettings()
    l.recordApplied(listenSetting("47801"), profile: "a")
    check(l.editStart(lOn("a", ":47800", 1)) == EditStart(kind: .listen, basis: .saved, rows: [], port: "47801", profile: "a"), "V3R-1 待ち受けポート: 同じプロファイルの保存済みのポートは、編集の元にする")
    check(l.editStart(lOn("b", ":50000", 120)) == EditStart(kind: .listen, basis: .published, rows: [], port: "50000", profile: "b"), "V3R-1 待ち受けポート: 別のプロファイルの保存済みのポートを、編集の元にしない")
    check(l.note(lOn("a", ":47800", 1)).contains("プロファイル a の待ち受けポート: 47801"), "V3R-1 待ち受けポート: 案内に、プロファイルの名前を出す")
    var l2 = l
    check(l2.observe(lOn("b", ":47801", 1)) && l2.saved == nil && l2.editStart(lOn("b", ":50000", 1))?.port == "50000", "V3R-1 待ち受けポート: 新しい running が別のプロファイルを示したら捨てる")
    l.profileSwitched()
    check(l.saved == nil && l.editStart(lOn("b", ":50000", 1))?.basis == .published, "V3R-1 待ち受けポート: 切り替えが成功したら捨てる")
}

// ---------------------------------------------------------------- V3R-4: 一時ファイルの、実行する側での安全な読み取り

do {
    // 代役: 受け取った標準入力を、そのまま出力する (何を読んだかを、結果で見る)
    let echoCtl = tmp.appendingPathComponent("echoctl").path
    let echoLog = tmp.appendingPathComponent("echo-calls.log").path
    FileManager.default.createFile(atPath: echoCtl, contents: Data("#!/bin/sh\necho \"args=$*\" >> \(shellQuote(echoLog))\nprintf 'stdin=['; /bin/cat; printf ']\\n'\nexit 0\n".utf8))
    chmod(echoCtl, 0o755)
    func ecalls() -> [String] { ((try? String(contentsOfFile: echoLog, encoding: .utf8)) ?? "").split(separator: "\n").map(String.init) }
    let other = tmp.appendingPathComponent("different.json").path
    try! "replacement-not-original".write(toFile: other, atomically: true, encoding: .utf8)
    for mode in [CtlMode.direct, CtlMode.script] {
        let r = CtlRunner(path: echoCtl, mode: mode)
        let root = tmp.appendingPathComponent("race-\(mode)").path
        try! FileManager.default.createDirectory(atPath: root, withIntermediateDirectories: true)
        func leftovers() -> [String] { (try? FileManager.default.contentsOfDirectory(atPath: root)) ?? ["?"] }
        try? FileManager.default.removeItem(atPath: echoLog)
        // 置き換えなし: 内容がそのまま渡る
        let plain = r.addProfile(pname("office"), json: "original", tempRoot: root)
        check(plain.ok && plain.output == "stdin=[original]" && ecalls() == ["args=add-profile office"], "[\(mode)] V3R-4 置き換えなし: 書いた内容が、そのまま標準入力に渡る", "\(plain)")
        // レビューの差し替え試験: 書き終えた直後に、別のファイルへの symlink に置き換える → 別の内容を読まない (実行もしない)
        try? FileManager.default.removeItem(atPath: echoLog)
        let sym = r.addProfile(pname("office"), json: "original", tempRoot: root, afterWrite: { f in
            unlink(f)
            symlink(other, f)
        })
        check(!sym.ok && !sym.cancelled && !sym.output.contains("replacement-not-original") && sym.output.hasPrefix("実行しない: ") && sym.output.contains("安全に読めない") && ecalls().isEmpty,
              "[\(mode)] V3R-4 書き終えた直後に symlink へ置き換え: 代役は別の内容を読まない (実行しない)", "\(sym) \(ecalls())")
        check(leftovers() == [], "[\(mode)] V3R-4 symlink へ置き換えられた場合も、一時ファイルの場所を残さない", "\(leftovers())")
        check(FileManager.default.contents(atPath: other) == Data("replacement-not-original".utf8), "[\(mode)] V3R-4 symlink の先のファイルは、消さない・変えない")
        // FIFO へ置き換える → 待ちに入らず、すぐに断る
        try? FileManager.default.removeItem(atPath: echoLog)
        let t0 = Date()
        let fifo = r.addProfile(pname("office"), json: "original", tempRoot: root, afterWrite: { f in
            unlink(f)
            mkfifo(f, 0o600)
        })
        let took = Date().timeIntervalSince(t0)
        check(!fifo.ok && fifo.output.hasPrefix("実行しない: ") && fifo.output.contains("通常ファイルでない") && ecalls().isEmpty && took < 10, "[\(mode)] V3R-4 FIFO へ置き換え: 待ちに入らずに断る (\(String(format: "%.2f", took)) 秒)", "\(fifo)")
        check(leftovers() == [], "[\(mode)] V3R-4 FIFO へ置き換えられた場合も、一時ファイルの場所を残さない", "\(leftovers())")
        // ディレクトリ・消された場合・ハードリンクつき・大きくされた場合
        let cases: [(String, String, (String) -> Void)] = [
            ("ディレクトリへ置き換え", "通常ファイルでない", { f in unlink(f); mkdir(f, 0o700) }),
            ("消された", "開けない", { f in unlink(f) }),
            ("ほかの名前 (ハードリンク) を足された", "ハードリンク", { f in link(f, root + "/extra-link") }),
            ("上限より大きくされた", "大きすぎる", { f in try! Data(repeating: 0x20, count: maxProfileBytes + 1).write(to: URL(fileURLWithPath: f)) }),
        ]
        for (name, why, swap) in cases {
            try? FileManager.default.removeItem(atPath: echoLog)
            let x = r.addProfile(pname("office"), json: "original", tempRoot: root, afterWrite: swap)
            check(!x.ok && x.output.hasPrefix("実行しない: ") && x.output.contains(why) && ecalls().isEmpty, "[\(mode)] V3R-4 \(name): 実行しない", "\(x)")
            unlink(root + "/extra-link")
            for d in leftovers() { rmdir(root + "/" + d + "/profile.json"); rmdir(root + "/" + d) }   // ディレクトリへ置き換えた分 (unlink では消えない) の片付け
        }
        // 同じ利用者の通常ファイルへ置き換え (名前は同じ・中身は別): 利用者自身のファイルなので読む。root だけのファイルを読む経路ではない
        let own = r.addProfile(pname("office"), json: "original", tempRoot: root, afterWrite: { f in try! Data("own-other".utf8).write(to: URL(fileURLWithPath: f)) })
        check(own.ok && own.output == "stdin=[own-other]", "[\(mode)] V3R-4 利用者自身の通常ファイルの内容は、そのまま渡る (検査は、開いた fd の種類と所有者)", "\(own)")
    }
    // スクリプトそのものの検査: 所有者が違う・上限ちょうど・上限 + 1 より先を読まない
    let f = tmp.appendingPathComponent("safe-stdin.bin").path
    func runSafe(_ owner: uid_t, _ max: Int) -> (Int32, String) {
        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/bin/sh")
        p.arguments = ["-c", ctlShellCommand(path: "/usr/bin/wc", args: ["-c"], stdinFile: f, stdinOwner: owner, stdinMax: max)]
        let out = Pipe()
        p.standardOutput = out
        try! p.run()
        let d = out.fileHandleForReading.readDataToEndOfFile()
        p.waitUntilExit()
        return (p.terminationStatus, String(decoding: d, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines))
    }
    try! Data(repeating: 0x61, count: 100).write(to: URL(fileURLWithPath: f))
    check(runSafe(getuid(), 100) == (0, "100"), "V3R-4 スクリプト: 上限ちょうどの大きさは読む", "\(runSafe(getuid(), 100))")
    check(runSafe(getuid(), 99) == (96, "@@lovyanvpn-stdin=refused:size"), "V3R-4 スクリプト: 上限を 1 バイト超えたら、実行しない", "\(runSafe(getuid(), 99))")
    check(runSafe(getuid() &+ 1, 100) == (96, "@@lovyanvpn-stdin=refused:owner"), "V3R-4 スクリプト: 開いたファイルの所有者が、指定の利用者でなければ実行しない", "\(runSafe(getuid() &+ 1, 100))")
    chmod(f, 0)
    check(geteuid() == 0 || runSafe(getuid(), 100) == (96, "@@lovyanvpn-stdin=refused:open"), "V3R-4 スクリプト: 開けないファイルは実行しない")
    chmod(f, 0o600)
    // 終了コードは、実行したコマンドのもの
    let p = Process()
    p.executableURL = URL(fileURLWithPath: "/bin/sh")
    p.arguments = ["-c", ctlShellCommand(path: "/bin/sh", args: ["-c", "/bin/cat >/dev/null; exit 7"], stdinFile: f, stdinOwner: getuid())]
    try! p.run()
    p.waitUntilExit()
    check(p.terminationStatus == 7, "V3R-4 スクリプト: 終了コードは、実行したコマンドのもの", "\(p.terminationStatus)")
}

// ---------------------------------------------------------------- v3.1: パネルのタブの構成
do {
    check(PanelTab.allCases == [.status, .settings, .log], "タブ: 「状態」「設定」「ログ」の 3 つが、この順", "\(PanelTab.allCases)")
    check(PanelTab.allCases.map(\.title) == ["状態", "設定", "ログ"], "タブ: 見出し", "\(PanelTab.allCases.map(\.title))")
    check(PanelTab.allCases.first == .status && panelTabOnOpen(current: .status, editingSettings: false) == .status, "タブ: 開いたときの既定は「状態」")
    check(panelSections(.status) == [.health, .controls, .airPlay, .remoteMic, .profiles], "タブ「状態」: 接続状態・開始/停止/再起動・AirPlay 連動・リモートマイク・プロファイル (上から順)", "\(panelSections(.status))")
    check(panelSections(.settings) == [.settings, .loginItem, .appFooter], "タブ「設定」: 接続先/待ち受けポートの編集・ログイン項目・終了 (上から順)", "\(panelSections(.settings))")
    check(panelSections(.log) == [.log], "タブ「ログ」: 記録の末尾だけ", "\(panelSections(.log))")
    // 欄ごとの所属 (表を取り違えたときに、どの欄かが分かるよう、1 つずつ)
    let want: [(PanelSection, PanelTab)] = [(.health, .status), (.controls, .status), (.airPlay, .status), (.remoteMic, .status), (.profiles, .status),
                                             (.settings, .settings), (.loginItem, .settings), (.appFooter, .settings), (.log, .log)]
    for (s, t) in want { check(s.tab == t, "タブ: 欄 \(s.rawValue) は「\(t.title)」に出す", "\(s.tab)") }
    check(want.count == PanelSection.allCases.count && Set(want.map { $0.0 }) == Set(PanelSection.allCases), "タブ: 上の表が、全ての欄を尽くしている")
    let placed = PanelTab.allCases.flatMap(panelSections)
    check(placed.count == PanelSection.allCases.count && Set(placed) == Set(PanelSection.allCases), "タブ: どの欄も、ちょうど 1 つのタブに出る (漏れ・重なりが無い)", "\(placed)")
    check(PanelTab.allCases.allSatisfy { !panelSections($0).isEmpty }, "タブ: 空のタブが無い")
    // 注意が要る表示 (AirPlay 連動の不一致) は「状態」のタブ。見出しの印
    check(PanelSection.airPlay.tab == .status, "タブ: AirPlay 連動の不一致の表示は「状態」に置く")
    check(panelTabLabel(.status, attention: false) == "状態" && panelTabLabel(.status, attention: true) == "状態 ⚠", "タブ: 注意が要るときは、見出しに印を付ける", panelTabLabel(.status, attention: true))
    check(panelTabLabel(.settings, attention: false) == "設定" && panelTabLabel(.log, attention: false) == "ログ", "タブ: 注意が無ければ、見出しは名前だけ")
    // 開くときのタブ
    check(panelTabOnOpen(current: .log, editingSettings: false) == .status && panelTabOnOpen(current: .settings, editingSettings: false) == .status, "タブ: 開き直すと「状態」に戻る")
    check(panelTabOnOpen(current: .settings, editingSettings: true) == .settings, "タブ: 設定の編集中に開き直したら「設定」のまま (編集の欄を見失わない)")
    check(panelTabOnOpen(current: .log, editingSettings: true) == .status && panelTabOnOpen(current: .status, editingSettings: true) == .status, "タブ: 編集中でも、「設定」以外を開いていたなら「状態」")
    // v3.2: パネルは独立したウィンドウ。既定の大きさと、縮められる下限
    check(panelWidth == 400 && panelDefaultHeight >= 640 && panelDefaultHeight <= 680, "ウィンドウ: 既定の幅は従来どおり 400pt、既定の高さは 640〜680pt", "\(panelWidth) \(panelDefaultHeight)")
    check(panelLogAreaHeight < panelDefaultHeight && panelMinHeight < panelDefaultHeight && panelMinHeight > 0, "ウィンドウ: 記録の領域と、縮められる下限は、既定の高さより低い", "\(panelLogAreaHeight) \(panelMinHeight)")
    check(panelDefaultContentHeight(available: nil) == panelDefaultHeight && panelDefaultContentHeight(available: 0) == panelDefaultHeight, "ウィンドウ: 画面の大きさが分からなければ、既定の高さ")
    check(panelDefaultContentHeight(available: 1200) == panelDefaultHeight && panelDefaultContentHeight(available: panelDefaultHeight) == panelDefaultHeight, "ウィンドウ: 画面に収まるなら、既定の高さ (画面が大きくても、それ以上にしない)")
    check(panelDefaultContentHeight(available: 600) == 600 && panelDefaultContentHeight(available: panelDefaultHeight - 1) == panelDefaultHeight - 1, "ウィンドウ: 小さい画面では、収まる高さいっぱいまで (画面より大きくしない)", "\(panelDefaultContentHeight(available: 600))")
    check(panelDefaultContentHeight(available: 200) == 200, "ウィンドウ: 縮められる下限より小さい画面でも、画面より大きくしない", "\(panelDefaultContentHeight(available: 200))")
    // v3.2: 見ているタブ (viewing) は、ウィンドウが表示されていて、最小化されていない間の、選んでいるタブ
    for tab in PanelTab.allCases {
        check(panelViewing(shown: true, miniaturized: false, tab: tab) == tab, "見ているタブ: 表示されていて最小化されていなければ、選んでいるタブ (\(tab.rawValue))")
        check(panelViewing(shown: false, miniaturized: false, tab: tab) == nil, "見ているタブ: 閉じている間は、無い (\(tab.rawValue))")
        check(panelViewing(shown: true, miniaturized: true, tab: tab) == nil && panelViewing(shown: false, miniaturized: true, tab: tab) == nil, "見ているタブ: 最小化している間は、無い (\(tab.rawValue))")
    }
}

// ---------------------------------------------------------------- V31R-1: 見ていない失敗の結果 (タブの見出しの印)
do {
    var u = UnseenFailures()
    check(PanelTab.allCases.allSatisfy { !u.marked($0) && u.carriedNote($0) == nil }, "見ていない失敗: 初めは、どのタブにも無い")
    // 印を付けるのは、失敗で、そのタブを開いていないときだけ
    u.resultArrived(tab: .status, failed: false, viewing: .settings)
    check(!u.marked(.status), "見ていない失敗: 成功・取り消しでは印を付けない")
    u.resultArrived(tab: .status, failed: true, viewing: .status)
    check(!u.marked(.status), "見ていない失敗: そのタブを開いていれば、失敗でも印を付けない")
    u.resultArrived(tab: .status, failed: true, viewing: .settings)
    check(u.marked(.status) && !u.marked(.settings) && !u.marked(.log), "見ていない失敗: 別のタブを開いている間の失敗は、所属のタブに印を付ける")
    u.resultArrived(tab: .log, failed: true, viewing: nil)
    check(u.marked(.log), "見ていない失敗: パネルを閉じている間 (viewing = nil) の失敗も、印を付ける")
    // 見出し
    check(panelTabAttention(.status, airPlayMismatch: false, unseen: u) && panelTabAttention(.log, airPlayMismatch: false, unseen: u) && !panelTabAttention(.settings, airPlayMismatch: false, unseen: u),
          "見出しの印: 見ていない失敗があるタブに付く")
    check(panelTabAttention(.status, airPlayMismatch: true, unseen: UnseenFailures()) && !panelTabAttention(.settings, airPlayMismatch: true, unseen: UnseenFailures()) && !panelTabAttention(.log, airPlayMismatch: true, unseen: UnseenFailures()),
          "見出しの印: AirPlay 連動の不一致は、従来どおり「状態」だけ")
    check(!panelTabAttention(.status, airPlayMismatch: false, unseen: UnseenFailures()), "見出しの印: どちらも無ければ付かない")
    // 印を消すのは、そのタブを開いたときだけ
    u.resultArrived(tab: .status, failed: false, viewing: .settings)
    u.viewed(.settings)
    check(u.marked(.status) && u.marked(.log), "見ていない失敗: 後の成功・別のタブを開くことでは、印は消えない")
    u.viewed(.status)
    check(!u.marked(.status) && u.marked(.log), "見ていない失敗: 開いたタブの印だけが消える")
    // 次の操作の開始: 見ていない失敗の文を写す
    u.operationStarted(previousMessage: "記録を読めない:\n理由1", wasError: true, tab: .log)
    check(u.marked(.log) && u.carriedNote(.log)?.contains("理由1") == true && u.carriedNote(.log)?.hasPrefix("前の操作の失敗") == true && u.carriedNote(.status) == nil, "見ていない失敗: 次の操作が始まるとき、見ていない失敗の文を写す", u.carriedNote(.log) ?? "nil")
    u.operationStarted(previousMessage: "再起動: 実行した", wasError: false, tab: .status)
    u.operationStarted(previousMessage: "", wasError: true, tab: .log)
    u.operationStarted(previousMessage: "開始に失敗した", wasError: true, tab: .status)   // 「状態」は、もう見た
    check(u.carried == [.log: ["記録を読めない:\n理由1"]], "見ていない失敗: 写すのは、見ていないタブの失敗の文だけ (成功・空・見た失敗は写さない)", "\(u.carried)")
    // 上限: 新しいほうから 3 件。省いた件数を出す
    for i in 2...5 {
        u.resultArrived(tab: .log, failed: true, viewing: .status)
        u.operationStarted(previousMessage: "理由\(i)", wasError: true, tab: .log)
    }
    check(u.carried[.log] == ["理由3", "理由4", "理由5"] && u.omitted[.log] == 2 && UnseenFailures.maxCarried == 3, "見ていない失敗: 写しは新しいほうから 3 件まで", "\(u.carried) \(u.omitted)")
    check(u.carriedNote(.log)?.contains("理由5") == true && u.carriedNote(.log)?.contains("理由2") == false && u.carriedNote(.log)?.contains("失敗が 2 件") == true, "見ていない失敗: 省いた件数を出す (黙って捨てない)", u.carriedNote(.log) ?? "nil")
    // 開いたら印が消え、写しは次の操作の開始まで残る
    u.viewed(.log)
    check(!u.marked(.log) && u.carriedNote(.log) != nil, "見ていない失敗: タブを開くと印が消え、写した文は出たまま")
    u.operationStarted(previousMessage: "", wasError: false, tab: .status)
    check(u.carriedNote(.log) == nil && u.carried.isEmpty && u.omitted.isEmpty, "見ていない失敗: 見たあとの写しは、次の操作の開始で捨てる", "\(u.carried)")
    // 見たあとに、同じタブで新しい失敗 (見ていない): 見た写しは捨て、新しい失敗だけを写す
    var v = UnseenFailures()
    v.resultArrived(tab: .log, failed: true, viewing: nil)
    v.operationStarted(previousMessage: "古い失敗", wasError: true, tab: .log)
    v.viewed(.log)
    v.resultArrived(tab: .log, failed: true, viewing: .status)
    v.operationStarted(previousMessage: "新しい失敗", wasError: true, tab: .log)
    check(v.marked(.log) && v.carried == [.log: ["新しい失敗"]], "見ていない失敗: 見た写しは捨て、見ていない新しい失敗だけを残す", "\(v.carried)")
}

// ------------------------------------------------------------ MTU 検査と set-mtu 許可リスト
do {
    for good in ["576", "1200", "1280", "1400", "1500"] {
        if case .success(let v) = validateMTU(good), v.argument == good {
            check(true, "validateMTU(\(good)) 受理")
            check(ctlArgsAllowed(["set-mtu", good]), "ctlArgsAllowed set-mtu \(good)")
            check(CtlSetting.mtu(v).args == ["set-mtu", good], "CtlSetting.mtu.args(\(good))")
        } else {
            check(false, "validateMTU(\(good)) 受理")
        }
    }
    for bad in ["", "575", "1501", "01400", "-1200", " 1200", "1200 ", "abc", "１２００"] {
        if case .failure = validateMTU(bad) {
            check(true, "validateMTU(\(bad)) 拒否")
        } else {
            check(false, "validateMTU(\(bad)) 拒否")
        }
        check(!ctlArgsAllowed(["set-mtu", bad]), "ctlArgsAllowed set-mtu \(bad) 拒否")
    }
    check(!ctlArgsAllowed(["set-mtu"]), "ctlArgsAllowed set-mtu 引数なし拒否")
    check(!ctlArgsAllowed(["set-mtu", "1200", "1400"]), "ctlArgsAllowed set-mtu 引数過多拒否")
}

// ------------------------------------------------------------ リモートマイク (プロトコル・認証・リプレイ・ジッタ/ドリフト・feth 検証)
do {
    // 1. 鍵生成と hex 往復・不正値拒否
    let k1 = RemoteMicKey.generate()
    let k2 = RemoteMicKey.generate()
    check(k1.bytes.count == 32 && k1.hexString.count == 64 && k1 != k2, "RemoteMicKey: 32バイト鍵の生成")
    check(RemoteMicKey(hex: k1.hexString) == k1, "RemoteMicKey: hex 往復一致")
    check(RemoteMicKey(hex: k1.hexString.uppercased()) == k1, "RemoteMicKey: 大文字 hex 受理")
    check(RemoteMicKey(hex: "abcd") == nil && RemoteMicKey(hex: String(repeating: "z", count: 64)) == nil, "RemoteMicKey: 短すぎ・非hex 拒否")
    check(RemoteMicKey(hex: "+f" + String(repeating: "00", count: 31)) == nil, "RemoteMicKey: 符号付き文字 (+f) 拒否")

    // 2. 全パケット型のエンコード/デコード + MTU 1200 収容 + 改ざん・鍵違い拒否
    let pcm480 = (0..<480).map { i -> Int16 in Int16(sin(Double(i) * 0.1) * 16000.0) }
    let packets: [RemoteMicPacket] = [
        .hello(clientNonce: 0x1122334455667788, sampleRate: 24000, frameSamples: 480),
        .hello(clientNonce: 0x1122334455667789, sampleRate: 24000, frameSamples: 480, autoStart: true),
        .welcome(clientNonce: 0x1122334455667788, serverNonce: 0xAABBCCDDEEFF0011, sampleRate: 24000, frameSamples: 480),
        .audio(sessionID: 0xAABBCCDDEEFF0011, seq: 42, sampleRate: 24000, pcm: pcm480),
        .ack(sessionID: 0xAABBCCDDEEFF0011, ackSeq: 42, flags: 0),
        .ack(sessionID: 0xAABBCCDDEEFF0011, ackSeq: 43, flags: RemoteMicAckFlags.demandValid | RemoteMicAckFlags.demandActive, demandGen: 7),
        .bye(sessionID: 0xAABBCCDDEEFF0011, reason: RemoteMicByeReason.outputLost.rawValue),
        .standby(clientNonce: 0x1111222233334444, capabilities: RemoteMicStandbyCaps.autoStart | RemoteMicStandbyCaps.autoStop, lastDemandGen: 5),
        .standbyAck(clientNonce: 0x1111222233334444, demandGen: 6, flags: RemoteMicStandbyAckFlags.demandValid | RemoteMicStandbyAckFlags.demandActive | RemoteMicStandbyAckFlags.deviceReady)
    ]
    for pkt in packets {
        let encoded = RemoteMicCodec.encode(pkt, key: k1)
        check(encoded.count + 28 <= 1200, "RemoteMicCodec: IP+UDP 込み MTU 1200 以下 (len=\(encoded.count))")
        check(RemoteMicCodec.decode(encoded, key: k1) == pkt, "RemoteMicCodec: 往復デコード一致")
        check(RemoteMicCodec.decode(encoded, key: k2) == nil, "RemoteMicCodec: 鍵不一致を拒否")
        var tampered = encoded
        tampered[tampered.count / 2] ^= 0x01
        check(RemoteMicCodec.decode(tampered, key: k1) == nil, "RemoteMicCodec: ペイロード 1bit 改ざんを拒否")
        var tamperedMAC = encoded
        tamperedMAC[tamperedMAC.count - 1] ^= 0x80
        check(RemoteMicCodec.decode(tamperedMAC, key: k1) == nil, "RemoteMicCodec: MAC 1bit 改ざんを拒否")
    }
    // 新 ACK (demandGen 付き) でもペイロード長は旧版互換の 20B (全体 42B = 6 + 20 + 16) を維持すること
    let ackWithGen = RemoteMicCodec.encode(.ack(sessionID: 1, ackSeq: 2, flags: RemoteMicAckFlags.demandValid | RemoteMicAckFlags.demandActive, demandGen: 12345), key: k1)
    check(ackWithGen.count == 42, "RemoteMicCodec: demandGen 付き ACK も旧版互換の 42B を維持 (len=\(ackWithGen.count))")
    check(RemoteMicCodec.decode(ackWithGen, key: k1) == .ack(sessionID: 1, ackSeq: 2, flags: RemoteMicAckFlags.demandValid | RemoteMicAckFlags.demandActive, demandGen: 12345), "RemoteMicCodec: demandGen 付き ACK 往復一致")
    // sessionID=0 や seq=0 の audio は拒否
    let badAudio = RemoteMicCodec.encode(.audio(sessionID: 0, seq: 1, sampleRate: 24000, pcm: [1, 2]), key: k1)
    check(RemoteMicCodec.decode(badAudio, key: k1) == nil, "RemoteMicCodec: sessionID=0 の audio を拒否")
    let badSeq = RemoteMicCodec.encode(.audio(sessionID: 1, seq: 0, sampleRate: 24000, pcm: [1, 2]), key: k1)
    check(RemoteMicCodec.decode(badSeq, key: k1) == nil, "RemoteMicCodec: seq=0 の audio を拒否")

    // 3. リプレイ防止ウィンドウ
    var rw = MicReplayWindow()
    check(!rw.accept(0), "MicReplayWindow: seq=0 を拒否")
    check(rw.accept(1) && rw.accept(2) && rw.accept(4) && rw.accept(3), "MicReplayWindow: 順序逆転を受理")
    check(!rw.accept(2) && !rw.accept(3), "MicReplayWindow: 重複を拒否")
    check(rw.accept(100) && !rw.accept(36) && rw.accept(37), "MicReplayWindow: 64幅境界 (36=拒否, 37=受理)")

    // 4. ACK トラッカー
    var atTracker = MicAckTracker()
    check(!atTracker.accept(ackSeq: 0, lastSentSeq: 10), "MicAckTracker: ackSeq=0 拒否")
    check(!atTracker.accept(ackSeq: 11, lastSentSeq: 10), "MicAckTracker: 未送信 seq 拒否")
    check(atTracker.accept(ackSeq: 5, lastSentSeq: 10), "MicAckTracker: 正常 ACK 受理")
    check(!atTracker.accept(ackSeq: 4, lastSentSeq: 10), "MicAckTracker: 巻き戻り ACK 拒否")
    check(!atTracker.accept(ackSeq: 5, lastSentSeq: 10), "MicAckTracker: 同値 ACK 再送を拒否")
    check(atTracker.accept(ackSeq: 10, lastSentSeq: 10), "MicAckTracker: 前進 ACK 受理")

    // 5. ジッタバッファ (アンダーラン無音・24kHz->48kHz 変換・+100ppm/-100ppm 長時間ドリフト吸収)
    let jb = MicJitterBuffer(sampleRate: 24000)
    var outBuf = [Float](repeating: 1.0, count: 480)
    let beforePrime = outBuf.withUnsafeMutableBufferPointer { jb.pop(count: 480, into: $0.baseAddress!) }
    check(!beforePrime && outBuf.allSatisfy { $0 == 0.0 }, "MicJitterBuffer: 未プライミング時は無音")

    // 24kHz パケットを 48kHz デバイス (rateRatio=0.5) で再生
    let jbResample = MicJitterBuffer(sampleRate: 24000)
    for _ in 0..<4 { jbResample.push(pcmInt16: [Int16](repeating: 16384, count: 480)) }
    var out960 = [Float](repeating: 0.0, count: 960)
    let okResample = out960.withUnsafeMutableBufferPointer { jbResample.pop(count: 960, into: $0.baseAddress!, rateRatio: 0.5) }
    check(okResample && abs(out960[100] - 0.5) < 0.02, "MicJitterBuffer: 24kHz->48kHz リサンプル再生")

    // 長時間 +416ppm ドリフトシミュレーション (高水位 2160 を超えて補正が働き溢れず安定)
    let jbDriftPos = MicJitterBuffer(sampleRate: 24000)
    for _ in 0..<3 { jbDriftPos.push(pcmInt16: [Int16](repeating: 8192, count: 480)) }
    var tmp480 = [Float](repeating: 0, count: 480)
    for i in 0..<4000 {
        let extra = (i % 10 == 0) ? 2 : 0
        jbDriftPos.push(pcmInt16: [Int16](repeating: 8192, count: 480 + extra))
        _ = tmp480.withUnsafeMutableBufferPointer { jbDriftPos.pop(count: 480, into: $0.baseAddress!) }
    }
    check(jbDriftPos.driftCorrections > 0 && jbDriftPos.overruns == 0 && jbDriftPos.underruns == 0, "MicJitterBuffer: 正方向ドリフト補正 (corr=\(jbDriftPos.driftCorrections), over=\(jbDriftPos.overruns), under=\(jbDriftPos.underruns))")

    // 長時間 -416ppm ドリフトシミュレーション (低水位 840 を下回って補正が働き枯れず安定)
    let jbDriftNeg = MicJitterBuffer(sampleRate: 24000)
    for _ in 0..<3 { jbDriftNeg.push(pcmInt16: [Int16](repeating: 8192, count: 480)) }
    for i in 0..<6500 {
        let less = (i % 10 == 0) ? 2 : 0
        jbDriftNeg.push(pcmInt16: [Int16](repeating: 8192, count: 480 - less))
        _ = tmp480.withUnsafeMutableBufferPointer { jbDriftNeg.pop(count: 480, into: $0.baseAddress!) }
    }
    check(jbDriftNeg.driftCorrections > 0 && jbDriftNeg.overruns == 0 && jbDriftNeg.underruns == 0, "MicJitterBuffer: 負方向ドリフト補正 (corr=\(jbDriftNeg.driftCorrections), over=\(jbDriftNeg.overruns), under=\(jbDriftNeg.underruns))")

    // 6. トンネル IP サブネット判定
    let iface = TunnelInterfaceIPv4(
        name: "feth11100", ip: "10.99.1.2", netmask: "255.255.255.0",
        ipRaw: TunnelInterfaceIPv4.parseIPv4("10.99.1.2")!,
        maskRaw: TunnelInterfaceIPv4.parseIPv4("255.255.255.0")!
    )
    check(iface.defaultResponderIP == "10.99.1.1", "TunnelInterfaceIPv4: 既定 responder IP 推定")
    check(iface.contains(ip: "10.99.1.1") && !iface.contains(ip: "192.168.1.1"), "TunnelInterfaceIPv4: 同一サブネット判定")

    // 7. VPN 連動ガード
    check(remoteMicAllowedByVPN(evaluate(profiled(), now: at(1))), "remoteMicAllowedByVPN: connected は許可")
    check(!remoteMicAllowedByVPN(evaluate(profiled(["state": "stopped"]), now: at(1))), "remoteMicAllowedByVPN: stopped は拒否")
    check(!remoteMicAllowedByVPN(evaluate(.missing, now: at(1))), "remoteMicAllowedByVPN: unknown は拒否")

    // 8. 多チャンネル (8ch + ChannelLayout / VoiceProcessingIO 相当) のモノラル化と 48kHz->24kHz 変換
    if let layout = AVAudioChannelLayout(layoutTag: kAudioChannelLayoutTag_DiscreteInOrder | 8) {
        let fmt8ch = AVAudioFormat(commonFormat: .pcmFormatFloat32, sampleRate: 48000, interleaved: false, channelLayout: layout)
        if let mono48 = AVAudioFormat(commonFormat: .pcmFormatFloat32, sampleRate: 48000, channels: 1, interleaved: false),
           let target24 = AVAudioFormat(commonFormat: .pcmFormatFloat32, sampleRate: 24000, channels: 1, interleaved: false),
           let inBuf = AVAudioPCMBuffer(pcmFormat: fmt8ch, frameCapacity: 1024),
           let conv = AVAudioConverter(from: mono48, to: target24) {
            inBuf.frameLength = 1024
            if let ptrs = inBuf.floatChannelData {
                for c in 0..<8 {
                    for i in 0..<1024 {
                        ptrs[c][i] = sin(Float(i) * 0.1) * 0.5
                    }
                }
            }
            let monoBuf = RemoteMicPCMConverter.downmixToMono(inBuf, monoFormat: mono48)
            check(monoBuf != nil && monoBuf?.frameLength == 1024, "RemoteMicPCMConverter: 8ch->1ch ダウンミックス成功")
            if let monoBuf, let outBuf = AVAudioPCMBuffer(pcmFormat: target24, frameCapacity: 600) {
                var provided = false
                var convErr: NSError?
                let st = conv.convert(to: outBuf, error: &convErr) { _, outStatus in
                    if provided { outStatus.pointee = .noDataNow; return nil }
                    provided = true
                    outStatus.pointee = .haveData
                    return monoBuf
                }
                var peak: Float = 0
                if let ch = outBuf.floatChannelData?[0] {
                    for i in 0..<Int(outBuf.frameLength) { peak = max(peak, abs(ch[i])) }
                }
                check(st != .error && outBuf.frameLength > 0 && peak > 0.35, "RemoteMicPCMConverter: 8ch 経由 48kHz->24kHz 変換で無音にならない (peak=\(peak))")
            }
        } else {
            check(false, "RemoteMicPCMConverter: 8ch テスト用変換器初期化失敗")
        }
    } else {
        check(false, "RemoteMicPCMConverter: 8ch テスト用レイアウト初期化失敗")
    }

    // 9. MicDemandTracker (フェイルクローズ・世代逆転・同一世代矛盾・手動時の利用前→利用中→終了)
    var dtAuto = MicDemandTracker(autoStarted: true, autoStopEnabled: true)
    check(dtAuto.observe(demandValid: true, demandActive: true, demandGen: 10) == .keepRunning, "MicDemandTracker(auto): 需要あり継続")
    check(dtAuto.observe(demandValid: true, demandActive: false, demandGen: 9) == .keepRunning, "MicDemandTracker(auto): 古い世代の遅延パケットは無視")
    if case .stopNow = dtAuto.observe(demandValid: true, demandActive: false, demandGen: 10) {
        check(true, "MicDemandTracker(auto): 同一世代矛盾はフェイルクローズ停止")
    } else {
        check(false, "MicDemandTracker(auto): 同一世代矛盾が停止しなかった")
    }
    var dtAutoInvalid = MicDemandTracker(autoStarted: true, autoStopEnabled: true)
    if case .stopNow = dtAutoInvalid.observe(demandValid: false, demandActive: true, demandGen: 1) {
        check(true, "MicDemandTracker(auto): 監視無効(demandValid=false)はフェイルクローズ停止")
    } else {
        check(false, "MicDemandTracker(auto): 監視無効が停止しなかった")
    }
    var dtAutoEnd = MicDemandTracker(autoStarted: true, autoStopEnabled: true)
    check(dtAutoEnd.observe(demandValid: true, demandActive: true, demandGen: 1) == .keepRunning, "MicDemandTracker(auto): 世代1需要あり")
    if case .stopNow = dtAutoEnd.observe(demandValid: true, demandActive: false, demandGen: 2) {
        check(true, "MicDemandTracker(auto): 世代2需要終了で即停止")
    } else {
        check(false, "MicDemandTracker(auto): 世代2需要終了で停止しなかった")
    }

    var dtManual = MicDemandTracker(autoStarted: false, autoStopEnabled: true)
    check(dtManual.observe(demandValid: true, demandActive: false, demandGen: 1) == .keepRunning, "MicDemandTracker(manual): 利用前(false)では止めない")
    check(dtManual.observe(demandValid: true, demandActive: true, demandGen: 2) == .keepRunning, "MicDemandTracker(manual): 利用中(true)を観測")
    if case .stopNow = dtManual.observe(demandValid: true, demandActive: false, demandGen: 3) {
        check(true, "MicDemandTracker(manual): 利用中→終了(false)で自動停止")
    } else {
        check(false, "MicDemandTracker(manual): 利用中→終了で自動停止しなかった")
    }

    var dtManualOff = MicDemandTracker(autoStarted: false, autoStopEnabled: false)
    check(dtManualOff.observe(demandValid: true, demandActive: true, demandGen: 1) == .keepRunning, "MicDemandTracker(manual-off): true 継続")
    check(dtManualOff.observe(demandValid: true, demandActive: false, demandGen: 2) == .keepRunning, "MicDemandTracker(manual-off): 自動停止オフなら false でも継続")

    // 10. RemoteMicKeyStore (0700 ディレクトリ / 0600 ファイル原子的保存・symlink 拒否・過剰権限拒否)
    let ksTmp = URL(fileURLWithPath: NSTemporaryDirectory()).appendingPathComponent("lovyanvpn-keystore-\(UUID().uuidString)", isDirectory: true)
    let ksDir = ksTmp.appendingPathComponent("LovyanVPN", isDirectory: true)
    defer { try? FileManager.default.removeItem(at: ksTmp) }
    check(RemoteMicKeyStore.load(directory: ksDir) == nil, "RemoteMicKeyStore: 未作成時は nil")
    check(RemoteMicKeyStore.save(k1, directory: ksDir), "RemoteMicKeyStore: 初回保存成功")
    check(RemoteMicKeyStore.load(directory: ksDir) == k1, "RemoteMicKeyStore: 保存した鍵を正しく読込")
    var stDir = stat()
    var stFile = stat()
    let keyPath = RemoteMicKeyStore.keyFileURL(directory: ksDir).path
    check(lstat(ksDir.path, &stDir) == 0 && (stDir.st_mode & 0o777) == 0o700, "RemoteMicKeyStore: ディレクトリ権限は 0700")
    check(lstat(keyPath, &stFile) == 0 && (stFile.st_mode & 0o777) == 0o600, "RemoteMicKeyStore: 鍵ファイル権限は 0600")
    check(RemoteMicKeyStore.save(k2, directory: ksDir) && RemoteMicKeyStore.load(directory: ksDir) == k2, "RemoteMicKeyStore: 上書き原子的更新")
    // group/other 読取可 (0644) は拒否
    _ = chmod(keyPath, 0o644)
    check(RemoteMicKeyStore.load(directory: ksDir) == nil, "RemoteMicKeyStore: 権限 0644 の鍵ファイルは読込拒否")
    // symlink は読込・保存とも拒否
    _ = unlink(keyPath)
    let decoy = ksTmp.appendingPathComponent("decoy.key").path
    FileManager.default.createFile(atPath: decoy, contents: Data((k1.hexString + "\n").utf8))
    _ = chmod(decoy, 0o600)
    _ = symlink(decoy, keyPath)
    check(RemoteMicKeyStore.load(directory: ksDir) == nil, "RemoteMicKeyStore: symlink の鍵ファイルは読込拒否")
    check(!RemoteMicKeyStore.save(k1, directory: ksDir), "RemoteMicKeyStore: symlink 上書き保存を拒否")
    _ = unlink(keyPath)
    check(RemoteMicKeyStore.save(k1, directory: ksDir) && RemoteMicKeyStore.delete(directory: ksDir) && RemoteMicKeyStore.load(directory: ksDir) == nil, "RemoteMicKeyStore: 削除後は nil")
}

print("")
print("結果: ok=\(okCount) FAIL=\(ngCount)")
exit(ngCount == 0 ? 0 : 1)
