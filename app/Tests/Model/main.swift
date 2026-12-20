import AppKit
import Foundation

// 画面の状態 (Sources/App/AppModel.swift) の連続操作の試験。AppModel と Sources/Core は製品のソースそのもので、
// 置き換えるのは下の 2 つ (起動時の引数と、記録のウインドウ) だけ。画面は出さない。
// 実物の lovyanvpnctl・設定・管理者の確認は使わない: 状態は一時ディレクトリのファイル、lovyanvpnctl は代役。
//   app/test.sh が作って実行する。終了コード: 0 = 全部合格 / 1 = 不合格あり

struct Options {
    var statusPath: String
    var runner: CtlRunner
    var airPlayPlistPath: String
}
final class LogWindow {
    func show(text: String, readAt: Date) {}
}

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

let tmp = FileManager.default.temporaryDirectory.appendingPathComponent("lovyanvpn-app-model-test-\(ProcessInfo.processInfo.processIdentifier)")
try! FileManager.default.createDirectory(at: tmp, withIntermediateDirectories: true)
defer { try? FileManager.default.removeItem(at: tmp) }
let statusPath = tmp.appendingPathComponent("status.json").path
let callLog = tmp.appendingPathComponent("calls.log").path
let failFlag = tmp.appendingPathComponent("fail").path
let fakeCtl = tmp.appendingPathComponent("lovyanvpnctl").path
let stdinCopy = tmp.appendingPathComponent("stdin.bin").path
let activeFile = tmp.appendingPathComponent("active").path
let activeLog = tmp.appendingPathComponent("active.log").path

// 代役の lovyanvpnctl: 受け取った引数を記録する。fail のファイルが在る間は、理由を出して失敗する。
// add-profile は、標準入力の内容を写しておく。
// root 側の「有効なプロファイル」の代わりに、active のファイルを持つ: switch が成功したら書き換え、成功した呼び出しごとに
// 「その時点の有効なプロファイルと、引数」を active.log に残す (設定の適用が、どのプロファイルを書き換えたかを見る。V3R-1)
let fake = """
#!/bin/sh
printf '%s\\n' "$*" >> '\(callLog)'
if [ "$1" = add-profile ]; then /bin/cat > '\(stdinCopy)'; fi
if [ -e '\(failFlag)' ]; then echo "backend-test-failure (何も変えていない)" >&2; exit 1; fi
if [ "$1" = switch ]; then printf '%s' "$2" > '\(activeFile)'; fi
printf 'active=%s args=%s\\n' "$(/bin/cat '\(activeFile)' 2>/dev/null)" "$*" >> '\(activeLog)'
echo "設定を書き換えた"
exit 0
"""
FileManager.default.createFile(atPath: fakeCtl, contents: Data(fake.utf8))
chmod(fakeCtl, 0o700)
func calls() -> [String] { ((try? String(contentsOfFile: callLog, encoding: .utf8)) ?? "").split(separator: "\n").map(String.init) }
func resetCalls() { try? FileManager.default.removeItem(atPath: callLog) }
func activeCalls() -> [String] { ((try? String(contentsOfFile: activeLog, encoding: .utf8)) ?? "").split(separator: "\n").map(String.init) }
/// root 側の有効なプロファイル (代役) を決めて、記録を空にする。
func setActive(_ name: String) {
    try! name.write(toFile: activeFile, atomically: true, encoding: .utf8)
    try? FileManager.default.removeItem(atPath: activeLog)
}

/// 公開用の状態ファイルを書く (age = 何秒前に書いたことにするか。負なら先の時刻)。
/// 時刻は、書き手 (サービス) と同じく秒より細かく書く (ミリ秒。切り捨てで直前の操作より前の時刻にならないよう、2 ミリ秒
/// 足す): 「操作より後に書かれた公開状態か」の判定 (切り替えの反映・AirPlay の同期の向き) が、秒の切り捨てに左右されない。
func put(role: String = "initiator", state: String = "running", age: TimeInterval = 0, endpoints: [String]? = nil, listen: String? = nil,
         profile: String? = nil, profiles: [String]? = nil) {
    let f = ISO8601DateFormatter()
    f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
    var o: [String: Any] = ["schema": 1, "state": state, "updated_at": f.string(from: Date().addingTimeInterval(-age + 0.002)),
                            "interval_sec": 5, "role": role, "established": true]
    if let e = endpoints { o["endpoints"] = e }
    if let l = listen { o["listen"] = l }
    if let p = profile { o["profile"] = p }
    if let p = profiles { o["profiles"] = p }
    try! JSONSerialization.data(withJSONObject: o).write(to: URL(fileURLWithPath: statusPath), options: .atomic)
}
func removeStatus() { try? FileManager.default.removeItem(atPath: statusPath) }

func newModel() -> AppModel {
    AppModel(options: Options(statusPath: statusPath, runner: CtlRunner(path: fakeCtl, mode: .direct), airPlayPlistPath: tmp.appendingPathComponent("no-airplay.plist").path))
}
/// 操作が終わるまで、画面のスレッドの処理を回す。
func wait(_ model: AppModel) {
    let deadline = Date().addingTimeInterval(20)
    while model.busy != nil && Date() < deadline { RunLoop.main.run(until: Date().addingTimeInterval(0.01)) }
    if model.busy != nil { check(false, "操作が 20 秒で終わらない") }
}
func hosts(_ model: AppModel) -> [String] { model.draftRows.map { "\($0.host):\($0.port)" } }
func rowsText(_ model: AppModel) -> String { model.profileRowList.map { "\($0.name)[\($0.mark)]\($0.canSwitch ? "S" : "-")\($0.canRemove ? "R" : "-")" }.joined(separator: " ") }

// ---------------------------------------------------------------- AVR-1: 再起動前の再編集 (接続先)
do {
    resetCalls()
    put(endpoints: ["a.example:1", "b.example:2"])
    let model = newModel()
    model.beginEdit()
    check(model.draftKind == .endpoints && model.draftBasis == .published && hosts(model) == ["a.example:1", "b.example:2"], "接続先: 最初の編集の元は公開値", "\(hosts(model))")
    model.draftRows[0].host = "new.example"
    model.applySettings()
    wait(model)
    check(calls() == ["set-endpoints new.example:1,b.example:2"], "接続先: 1 回目の適用で渡す値", "\(calls())")
    check(model.draftKind == nil && !model.messageIsError && model.pending.saved?.args == ["set-endpoints", "new.example:1,b.example:2"], "接続先: 1 回目の適用が成功し、保存済みの値として持つ", model.message)
    check(model.pendingNote.contains("まだ反映されていない") && model.pendingNote.contains("new.example:1"), "接続先: 公開値は前のまま → 未反映の案内", model.pendingNote)
    // 再起動せずに、もう一度編集する (レビューの再現手順の 3)
    model.beginEdit()
    check(model.draftBasis == .saved && hosts(model) == ["new.example:1", "b.example:2"], "AVR-1: 再編集の元は 1 回目に適用した値 (a.example に戻らない)", "\(model.draftBasis) \(hosts(model))")
    model.draftRows[1].host = "second.example"
    // 編集中に公開値が変わっても、編集中の内容は書き換わらない
    put(endpoints: ["changed.example:9"])
    model.refresh()
    check(hosts(model) == ["new.example:1", "second.example:2"] && model.draftKind == .endpoints && model.draftBasis == .saved, "編集中の内容は、定期の読み取りで書き換わらない", "\(hosts(model))")
    model.applySettings()
    wait(model)
    check(calls().last == "set-endpoints new.example:1,second.example:2", "AVR-1: 2 回目の適用で渡す値は、1 回目の変更を含む (a.example:1 に戻さない)", "\(calls())")
    check(calls().count == 2 && !calls().contains { $0.contains("restart") || $0.contains("start") }, "適用は 2 回だけ。再起動は呼ばない", "\(calls())")
    check(model.pending.saved?.args == ["set-endpoints", "new.example:1,second.example:2"], "保存済みの値は 2 回目の値")

    // ------------------------------------------------------------ AVR-2: 反映を確認したら解消し、作り直さない
    // 古い状態・先の時刻・停止の記録の一致値では解消しない
    put(age: 120, endpoints: ["new.example:1", "second.example:2"])
    model.refresh()
    check(model.evaluation.health == .unknown && model.pending.saved != nil && model.pendingNote.contains("現在は確認できない"), "AVR-2: 古い一致値では解消しない (「現在は確認できない」)", model.pendingNote)
    model.beginEdit()
    check(model.draftBasis == .saved && hosts(model) == ["new.example:1", "second.example:2"], "AVR-1: 公開状態が古い間も、再編集の元は保存済みの値")
    model.cancelEdit()
    put(age: -120, endpoints: ["new.example:1", "second.example:2"])
    model.refresh()
    check(model.pending.saved != nil && model.pendingNote.contains("現在は確認できない"), "AVR-2: 先の時刻の一致値では解消しない", model.pendingNote)
    put(state: "stopped", endpoints: ["new.example:1", "second.example:2"])
    model.refresh()
    check(model.evaluation.health == .stopped && model.pending.saved != nil && model.pendingNote.contains("現在は確認できない"), "AVR-2: 停止の記録の一致値では解消しない", model.pendingNote)
    removeStatus()
    model.refresh()
    check(model.pending.saved != nil && model.pendingNote.contains("現在は確認できない"), "AVR-2: 状態ファイルが無い間は「現在は確認できない」", model.pendingNote)
    put(endpoints: ["a.example:1", "b.example:2"])
    model.refresh()
    check(model.pendingNote.contains("まだ反映されていない") && !model.pendingNote.contains("確認できない"), "AVR-2: 新しい公開状態に別の値 → 「まだ反映されていない」", model.pendingNote)
    // 新しい公開状態で一致 → 解消
    put(endpoints: ["new.example:1", "second.example:2"])
    model.refresh()
    check(model.pending.saved == nil && model.pendingNote.isEmpty, "AVR-2: 新しい公開状態で一致を観測 → 解消", model.pendingNote)
    // 一致 → 別値 (レビューの再現手順)
    put(endpoints: ["external.example:3"])
    model.refresh()
    check(model.pending.saved == nil && model.pendingNote.isEmpty, "AVR-2: 一致→別値で、未反映の案内を出し直さない", model.pendingNote)
    model.beginEdit()
    check(model.draftBasis == .published && hosts(model) == ["external.example:3"], "AVR-2: 解消したあとの編集の元は公開値", "\(hosts(model))")
    model.cancelEdit()
    // 一致 → 欠落 (項目・ファイル)、古い状態
    put()
    model.refresh()
    check(model.pending.saved == nil && model.pendingNote.isEmpty, "AVR-2: 一致→項目の欠落で、出し直さない", model.pendingNote)
    removeStatus()
    model.refresh()
    check(model.pending.saved == nil && model.pendingNote.isEmpty, "AVR-2: 一致→ファイルの欠落で、出し直さない", model.pendingNote)
    put(age: 120, endpoints: ["a.example:1"])
    model.refresh()
    check(model.pending.saved == nil && model.pendingNote.isEmpty, "AVR-2: 一致→古い状態で、出し直さない", model.pendingNote)
}

// ---------------------------------------------------------------- 一致→別値 / 一致→欠落 を、それぞれ解消の直後から
for (name, next) in [("別値", { put(endpoints: ["external.example:3"]) }), ("項目の欠落", { put() }), ("ファイルの欠落", { removeStatus() })] as [(String, () -> Void)] {
    resetCalls()
    put(endpoints: ["a.example:1"])
    let model = newModel()
    model.beginEdit()
    model.draftRows[0].host = "x.example"
    model.applySettings()
    wait(model)
    let before = model.pendingNote
    put(endpoints: ["x.example:1"])
    model.refresh()
    let resolved = model.pending.saved == nil
    next()
    model.refresh()
    check(before.contains("まだ反映されていない") && resolved && model.pending.saved == nil && model.pendingNote.isEmpty, "AVR-2: 適用→一致→\(name): 解消したまま", "before=\(before) after=\(model.pendingNote)")
}

// ---------------------------------------------------------------- 公開値と同じ値の適用 / 失敗した適用
do {
    resetCalls()
    put(endpoints: ["a.example:1"])
    let model = newModel()
    model.beginEdit()
    model.applySettings()
    wait(model)
    check(calls() == ["set-endpoints a.example:1"] && model.pending.saved == nil && model.pendingNote.isEmpty, "公開値と同じ値の適用: 反映待ちにならない (その場で一致を観測)", model.pendingNote)

    model.beginEdit()
    model.draftRows[0].host = "kept.example"
    model.applySettings()
    wait(model)
    FileManager.default.createFile(atPath: failFlag, contents: nil)
    model.beginEdit()
    model.draftRows[0].host = "failed.example"
    model.applySettings()
    wait(model)
    check(model.messageIsError && model.message.contains("backend-test-failure") && model.draftKind == .endpoints && hosts(model) == ["failed.example:1"], "失敗した適用: 理由を出し、編集の欄は開いたまま", model.message)
    check(model.pending.saved?.args == ["set-endpoints", "kept.example:1"], "失敗した適用: 保存済みの値は、前に成功した値のまま")
    try? FileManager.default.removeItem(atPath: failFlag)
    // 検査で弾く入力は、代役まで届かない (保存済みの値も変わらない)
    let n = calls().count
    model.draftRows[0].port = "0"
    model.applySettings()
    check(model.busy == nil && !model.draftErrors.isEmpty && calls().count == n && model.pending.saved?.args == ["set-endpoints", "kept.example:1"], "検査で弾いた入力: 何も実行しない", "\(model.draftErrors)")
}

// ---------------------------------------------------------------- AVR-1 / AVR-2: 待ち受けポート
do {
    resetCalls()
    put(role: "responder", listen: ":47800")
    let model = newModel()
    model.beginEdit()
    check(model.draftKind == .listen && model.draftBasis == .published && model.draftPort == "47800", "待ち受けポート: 最初の編集の元は公開値", model.draftPort)
    model.draftPort = "47801"
    model.applySettings()
    wait(model)
    model.beginEdit()
    check(model.draftBasis == .saved && model.draftPort == "47801", "AVR-1: 待ち受けポートの再編集の元は、直前に適用したポート (47800 に戻らない)", "\(model.draftBasis) \(model.draftPort)")
    put(role: "responder", listen: ":50000")
    model.refresh()
    check(model.draftPort == "47801", "待ち受けポート: 編集中の内容は、定期の読み取りで書き換わらない", model.draftPort)
    model.draftPort = "47802"
    model.applySettings()
    wait(model)
    check(calls() == ["set-listen 47801", "set-listen 47802"], "待ち受けポート: 渡す値 (ポートだけ)", "\(calls())")
    check(model.pendingNote.contains("まだ反映されていない") && model.pendingNote.contains("47802"), "待ち受けポート: 未反映の案内", model.pendingNote)
    put(role: "responder", age: 120, listen: ":47802")
    model.refresh()
    check(model.pending.saved != nil && model.pendingNote.contains("現在は確認できない"), "AVR-2: 待ち受けポートも、古い一致値では解消しない", model.pendingNote)
    put(role: "responder", listen: ":47802")
    model.refresh()
    check(model.pending.saved == nil && model.pendingNote.isEmpty, "AVR-2: 待ち受けポートの一致を観測 → 解消")
    put(role: "responder", listen: ":47999")
    model.refresh()
    check(model.pendingNote.isEmpty, "AVR-2: 待ち受けポートの一致→別値で、出し直さない", model.pendingNote)
    put(role: "responder")
    model.refresh()
    check(model.pendingNote.isEmpty, "AVR-2: 待ち受けポートの一致→欠落で、出し直さない", model.pendingNote)
}

// ---------------------------------------------------------------- プロファイル: 切り替えと、反映の確認
do {
    resetCalls()
    put(endpoints: ["a.example:1"], profile: "default", profiles: ["default", "office", "work"])
    let model = newModel()
    check(rowsText(model) == "default[有効]-- office[]SR work[]SR", "プロファイル: 一覧 (有効なものは切り替えも削除も出さない)", rowsText(model))
    // 有効なものの削除・一覧に無い名前・規則外の名前は、代役まで届かない
    model.removeProfile("default"); model.removeProfile("nope"); model.switchProfile("Bad Name"); model.switchProfile("a;id")
    check(model.busy == nil && calls().isEmpty, "プロファイル: 有効なものの削除と、規則に合わない名前の切り替えは、何も実行しない", "\(calls())")
    model.switchProfile("office")
    wait(model)
    check(calls() == ["switch office"] && !model.messageIsError && model.pendingSwitch.target == "office", "切り替え: 渡す引数は switch と名前だけ。成功したら切り替え待ちにする", "\(calls()) \(model.message)")
    check(!model.switchNote.contains("反映済み") && !model.message.contains("反映済み") && model.switchNote.contains("まだ default"), "切り替え: 成功の直後は「反映済み」と出さない (公開状態は、まだ前のプロファイル)", model.switchNote)
    check(rowsText(model) == "default[有効]S- office[切り替え先 (反映の確認待ち)]-- work[]SR", "切り替え待ち: 切り替え先は削除できない。元へ戻す切り替えは出す", rowsText(model))
    model.removeProfile("office")
    check(model.busy == nil && calls() == ["switch office"], "切り替え待ち: 切り替え先の削除は実行しない")
    // 名前が一致していても、切り替えの完了より前に書かれた公開状態・古い状態・停止の記録では、反映済みにしない
    put(age: 3, endpoints: ["a.example:1"], profile: "office", profiles: ["default", "office", "work"])
    model.refresh()
    check(model.evaluation.health == .connected && model.pendingSwitch.target == "office" && model.switchNote.contains("現在は確認できない") && !model.switchNote.contains("反映済み"), "切り替え: 完了より前に書かれた一致では、反映済みにしない", model.switchNote)
    put(age: 120, profile: "office", profiles: ["default", "office", "work"])
    model.refresh()
    check(model.pendingSwitch.target == "office" && model.switchNote.contains("現在は確認できない"), "切り替え: 古い一致では、反映済みにしない", model.switchNote)
    put(state: "stopped", age: -2, profile: "office", profiles: ["default", "office", "work"])
    model.refresh()
    check(model.pendingSwitch.target == "office" && model.switchNote.contains("現在は確認できない") && model.switchNote.contains("停止"), "切り替え: 停止の記録の一致では、反映済みにしない", model.switchNote)
    removeStatus()
    model.refresh()
    check(model.pendingSwitch.target == "office" && model.switchNote.contains("現在は確認できない"), "切り替え: 状態ファイルが無い間は「現在は確認できない」", model.switchNote)
    // 切り替えの完了より後に書かれた新しい running で一致 → 反映済み (age が負 = 今より少し先に書いたことにする。許す幅の内)
    put(age: -2, profile: "office", profiles: ["default", "office", "work"])
    model.refresh()
    check(model.pendingSwitch.target == nil && model.switchNote == "反映済み: プロファイル office で動いていることを確認した。", "切り替え: 完了より後の新しい running で一致を観測 → 反映済み", model.switchNote)
    check(rowsText(model) == "default[]SR office[有効]-- work[]SR", "切り替えの反映後: 有効の印が移る", rowsText(model))
    // そのあとの欠落・古い状態で、切り替え待ちを作り直さない。別のプロファイルを観測したら「反映済み」を消す
    removeStatus()
    model.refresh()
    check(model.pendingSwitch.target == nil && !model.switchNote.contains("切り替えた"), "切り替え: 反映済み→ファイルの欠落で、切り替え待ちを作り直さない", model.switchNote)
    put(age: -2, profile: "default", profiles: ["default", "office", "work"])
    model.refresh()
    check(model.pendingSwitch.target == nil && model.switchNote.isEmpty, "切り替え: 反映済み→別のプロファイルで、「反映済み」を出し続けない", model.switchNote)
    // 失敗した切り替え: 理由をそのまま出し、切り替え待ちにしない
    FileManager.default.createFile(atPath: failFlag, contents: nil)
    model.switchProfile("work")
    wait(model)
    check(model.messageIsError && model.message.contains("backend-test-failure") && model.pendingSwitch.target == nil && model.switchNote.isEmpty, "失敗した切り替え: root 側の理由を出し、切り替え待ちにしない", model.message)
    try? FileManager.default.removeItem(atPath: failFlag)
    check(!calls().contains { $0 == "start" || $0 == "restart" || $0 == "stop" }, "切り替えで、アプリが開始・停止・再起動を別に呼ぶことは無い (再起動は root 側の switch が行う)", "\(calls())")
}

// ---------------------------------------------------------------- プロファイル: 削除・名前の変更・追加
do {
    resetCalls()
    put(profile: "default", profiles: ["default", "office", "work"])
    let model = newModel()
    model.removeProfile("office")
    wait(model)
    check(calls() == ["remove-profile office"] && !model.messageIsError && model.message.contains("成功した") && model.pendingSwitch.target == nil, "削除: 渡す引数。切り替え待ちにはならない (再起動を伴わない)", "\(calls()) \(model.message)")
    put(profile: "default", profiles: ["default", "work"])
    model.refresh()
    check(rowsText(model) == "default[有効]-- work[]SR", "削除のあと: 次の読み取りで一覧が更新される", rowsText(model))
    // 名前の変更: 新しい名前を検査してから渡す
    model.beginRenameProfile("work")
    check(model.profileEdit == .rename("work") && model.profileNameDraft == "work", "名前の変更: 入力の初期値は今の名前")
    for (bad, why) in [("work", "同じ"), ("Work", "規則に合わない"), ("", "規則に合わない"), ("a b", "規則に合わない"), ("default", "既に在る")] {
        model.profileNameDraft = bad
        model.applyProfileEdit()
        check(model.busy == nil && model.profileErrors.count == 1 && model.profileErrors[0].contains(why) && model.profileEdit == .rename("work"), "名前の変更: \"\(bad)\" は弾く (\(why))", "\(model.profileErrors)")
    }
    check(calls().count == 1, "名前の変更: 弾いた入力は、代役まで届かない", "\(calls())")
    model.profileNameDraft = "job-2"
    model.applyProfileEdit()
    wait(model)
    check(calls().last == "rename-profile work job-2" && model.profileEdit == nil && !model.messageIsError && model.profileErrors.isEmpty, "名前の変更: 渡す引数は rename-profile と、旧・新の名前", "\(calls()) \(model.message)")
    // 有効なプロファイルの名前を変えた直後 (profile は古い名前のまま): 削除はどれにも出さない
    put(profile: "default", profiles: ["main", "job-2"])
    model.refresh()
    check(rowsText(model) == "main[]S- job-2[]S-" && profilesInfo(model.evaluation).note.contains("削除は出さない"), "有効なプロファイルの名前を変えた直後: 有効なものを判定できないので、削除を出さない", rowsText(model))
    let n = calls().count
    model.removeProfile("job-2")
    check(model.busy == nil && calls().count == n, "有効なものを判定できない間の削除は、実行しない")
    // 切り替え待ちの先の名前を変えたら、新しい名前で反映を待つ
    put(profile: "default", profiles: ["default", "job-2"])
    model.refresh()
    model.switchProfile("job-2")
    wait(model)
    model.beginRenameProfile("job-2")
    model.profileNameDraft = "job-3"
    model.applyProfileEdit()
    wait(model)
    check(model.pendingSwitch.target == "job-3", "切り替え待ちの先の名前を変えたら、新しい名前で待つ", "\(String(describing: model.pendingSwitch.target))")
    put(age: -2, profile: "job-3", profiles: ["default", "job-3"])
    model.refresh()
    check(model.switchNote.contains("反映済み") && model.switchNote.contains("job-3"), "名前を変えた切り替え先: 新しい名前の一致で反映済み", model.switchNote)

    // 追加: 名前と、クリップボードから読み込んだ内容 (ここでは直接渡す)
    resetCalls()
    try? FileManager.default.removeItem(atPath: stdinCopy)
    let json = "{\n  \"role\": \"initiator\",\n  \"psk\": \"PSK-SECRET'$(id) \\\"q\\\" 鍵\",\n  \"peer_public_key\": \"PEER\",\n  \"endpoints\": [\"a.example:1\"],\n  \"host_cidr\": \"10.99.2.2/24\"\n}\n"
    model.loadProfileJSON(json)
    check(model.profileJSON == nil, "追加: 入力を始める前の読み込みは無視する")
    model.beginAddProfile()
    check(model.profileEdit == .add && model.profileNameDraft.isEmpty && model.profileJSON == nil && model.profileJSONNote.isEmpty, "追加: 入力の始まりは空")
    model.profileNameDraft = "office"
    model.applyProfileEdit()
    check(model.busy == nil && model.profileErrors.first?.contains("読み込んでいない") == true && calls().isEmpty, "追加: 内容を読み込んでいなければ実行しない", "\(model.profileErrors)")
    model.loadProfileJSON(nil)
    check(model.profileJSON == nil && model.profileErrors.first?.contains("クリップボードに文字列が無い") == true, "追加: クリップボードに文字列が無い")
    model.loadProfileJSON(json)
    check(model.profileJSON == json && model.profileErrors.isEmpty && model.profileJSONNote.contains("psk") && !model.profileJSONNote.contains("PSK-SECRET") && !model.profileJSONNote.contains("PEER"), "追加: 読み込んだ内容の要約に、値を出さない", model.profileJSONNote)
    for (bad, why) in [("Office", "規則に合わない"), ("", "規則に合わない"), ("default", "既に在る")] {
        model.profileNameDraft = bad
        model.applyProfileEdit()
        check(model.busy == nil && model.profileErrors.first?.contains(why) == true && calls().isEmpty && model.profileJSON == json, "追加: 名前 \"\(bad)\" は弾く (\(why))", "\(model.profileErrors)")
    }
    // 失敗した追加: 理由をそのまま出し、入力は残す
    model.profileNameDraft = "office"
    FileManager.default.createFile(atPath: failFlag, contents: nil)
    model.applyProfileEdit()
    wait(model)
    check(model.messageIsError && model.message.contains("backend-test-failure") && model.profileEdit == .add && model.profileJSON == json && model.profileNameDraft == "office", "失敗した追加: root 側の理由を出し、入力は残す", model.message)
    check(!model.message.contains("PSK-SECRET"), "失敗した追加: 結果の表示に、内容を出さない")
    try? FileManager.default.removeItem(atPath: failFlag)
    model.applyProfileEdit()
    wait(model)
    check(calls() == ["add-profile office", "add-profile office"] && !model.messageIsError && model.message.contains("成功した"), "追加: 渡す引数は add-profile と名前だけ (内容は引数に無い)", "\(calls()) \(model.message)")
    check(FileManager.default.contents(atPath: stdinCopy) == Data(json.utf8), "追加: 内容は、変えずに標準入力で渡る")
    check(model.profileEdit == nil && model.profileJSON == nil && model.profileNameDraft.isEmpty && model.pendingSwitch.target == nil, "追加の成功: 貼り付けた内容を持ち続けない。切り替えはしない")
    // 取り消しでも、貼り付けた内容を捨てる
    model.beginAddProfile()
    model.loadProfileJSON(json)
    model.cancelProfileEdit()
    check(model.profileJSON == nil && model.profileEdit == nil, "追加の取り消し: 貼り付けた内容を捨てる")
    // 大きすぎる内容は、実行しない
    model.beginAddProfile()
    model.profileNameDraft = "big"
    model.loadProfileJSON(String(repeating: "x", count: maxProfileBytes + 1))
    model.applyProfileEdit()
    check(model.busy == nil && model.profileErrors.first?.contains("大きすぎる") == true && calls().count == 2, "追加: 大きすぎる内容は実行しない")
    model.cancelProfileEdit()
    // プロファイルの操作は、設定の編集中の内容と反映待ちに触れない
    put(endpoints: ["a.example:1"], profile: "default", profiles: ["default", "office"])
    model.refresh()
    model.beginEdit()
    model.draftRows[0].host = "edited.example"
    model.removeProfile("office")
    wait(model)
    check(model.draftKind == .endpoints && hosts(model) == ["edited.example:1"], "プロファイルの操作は、設定の編集中の内容を書き換えない", "\(hosts(model))")
    model.cancelEdit()
}

// ---------------------------------------------------------------- AirPlay 連動 (代役の defaults・killall)
do {
    let ap = tmp.appendingPathComponent("airplay")
    try! FileManager.default.createDirectory(at: ap, withIntermediateDirectories: true)
    let apLog = ap.appendingPathComponent("calls.log").path
    let domains = [ap.appendingPathComponent("system").path, ap.appendingPathComponent("root").path]
    let plistPath = domains[0] + ".plist"   // アプリが、管理者の確認なしで読む側
    let failWrite = ap.appendingPathComponent("fail-write").path
    // 代役の defaults: 「場所.plist」に、本物と同じ形式のファイルを置く・消す
    let fakeDefaults = """
    #!/bin/sh
    echo "defaults $1 $(/usr/bin/basename "$2")" >> '\(apLog)'
    f="$2.plist"
    case "$1" in
      write) [ -e '\(failWrite)' ] && { echo "defaults-test-failure" >&2; exit 1; }
             printf '<?xml version="1.0" encoding="UTF-8"?>\\n<plist version="1.0"><dict><key>forceAirPlay2NTP</key><integer>1</integer></dict></plist>\\n' > "$f" ;;
      read) [ -f "$f" ] || exit 1; echo 1 ;;
      export) if [ -f "$f" ]; then /bin/cat "$f"; else printf '<?xml version="1.0" encoding="UTF-8"?>\\n<plist version="1.0"><dict/></plist>\\n'; fi ;;
      delete) /bin/rm "$f" || exit 1 ;;
    esac
    exit 0
    """
    let fakeKillall = "#!/bin/sh\necho \"killall $1\" >> '\(apLog)'\nexit 0\n"
    let dPath = ap.appendingPathComponent("defaults").path, kPath = ap.appendingPathComponent("killall").path
    for (p, body) in [(dPath, fakeDefaults), (kPath, fakeKillall)] {
        FileManager.default.createFile(atPath: p, contents: Data(body.utf8))
        chmod(p, 0o700)
    }
    func apCalls() -> [String] { ((try? String(contentsOfFile: apLog, encoding: .utf8)) ?? "").split(separator: "\n").map(String.init) }
    func isOn() -> [Bool] { domains.map { FileManager.default.fileExists(atPath: $0 + ".plist") } }
    let runner = CtlRunner(path: fakeCtl, mode: .direct, airplay: AirPlayTools(defaults: dPath, killall: kPath, domains: domains))
    let kills = ["killall cfprefsd", "killall AirPlayXPCHelper", "killall audiomxd"]

    // 既定オフの挙動と UserDefaults への保存・再読込・オフ時の残存設定削除を別モデルで検証
    do {
        let suiteName = "com.lovyan03.lovyanvpn.test.\(UUID().uuidString)"
        let ud = UserDefaults(suiteName: suiteName)!
        defer { ud.removePersistentDomain(forName: suiteName) }
        resetCalls()
        put(state: "stopped", profile: "default", profiles: ["default"])
        let offModel = AppModel(options: Options(statusPath: statusPath, runner: runner, airPlayPlistPath: plistPath), defaults: ud)
        check(!offModel.airPlayLinkEnabled, "AirPlay: 既定はオフ")
        for action in [CtlAction.start, .restart, .stop] {
            offModel.perform(action)
            wait(offModel)
        }
        check(calls() == ["start", "restart", "stop"] && apCalls().isEmpty && isOn() == [false, false] && !offModel.messageIsError && !offModel.message.contains("AirPlay"),
              "AirPlay: オフのときは開始・再起動・停止のいずれでも AirPlay 設定・ヘルパーに触れない", "\(calls()) \(apCalls())")
        // 保存と再生成での読み出し
        offModel.airPlayLinkEnabled = true
        let reloaded = AppModel(options: Options(statusPath: statusPath, runner: runner, airPlayPlistPath: plistPath), defaults: ud)
        check(reloaded.airPlayLinkEnabled, "AirPlay: UserDefaults に保存したオン状態が再生成で復元される")
        // オンで開始したあとオフへ戻し、残存設定を削除できること
        reloaded.perform(.start)
        wait(reloaded)
        check(isOn() == [true, true] && reloaded.airPlaySetting == .on, "AirPlay: オンで開始すると設定がオンになる")
        reloaded.airPlayLinkEnabled = false
        try? FileManager.default.removeItem(atPath: apLog)
        reloaded.perform(.stop)
        wait(reloaded)
        check(apCalls().isEmpty && isOn() == [true, true], "AirPlay: オン→オフへ戻した後の停止では設定に触れない")
        reloaded.removeAirPlaySetting()
        wait(reloaded)
        check(!reloaded.messageIsError && isOn() == [false, false] && reloaded.airPlaySetting == .off, "AirPlay: オフ状態でも残存設定を removeAirPlaySetting で削除できる", reloaded.message)
    }

    resetCalls()
    try? FileManager.default.removeItem(atPath: apLog)
    put(state: "stopped", profile: "default", profiles: ["default"])
    let model = AppModel(options: Options(statusPath: statusPath, runner: runner, airPlayPlistPath: plistPath), defaults: nil, initialAirPlayLinkEnabled: true)
    check(model.airPlaySetting == .off && !model.airPlay.mismatch && model.airPlay.syncTo == nil && model.airPlay.text.contains("設定も無い"), "AirPlay: 停止中で設定なし → 一致", model.airPlay.text)
    // 開始: lovyanvpnctl start のあと、設定をオンにする
    model.perform(.start)
    wait(model)
    check(calls() == ["start"] && isOn() == [true, true] && apCalls().filter { $0.hasPrefix("killall") } == kills && !model.messageIsError && model.message.contains("AirPlay 連動の設定をオンにした"), "AirPlay: 開始で、設定を 2 か所ともオンにしてヘルパーを再起動する", "\(model.message) \(apCalls())")
    check(model.airPlaySetting == .on, "AirPlay: 操作のあとの読み直しで、設定値の表示が変わる")
    // 開始の直後は、公開状態がまだ停止の記録。ずれと判定せず、「設定を削除する」同期を出さない
    // (操作の履歴を渡さなければ、この公開状態と設定は「削除する向きの不一致」に見える)
    check(airPlayLink(model.evaluation, setting: model.airPlaySetting, now: Date()).syncTo == false && !model.airPlay.mismatch && model.airPlay.syncTo == nil && model.airPlay.text.contains("待っている"),
          "AirPlay: 開始の直後 (公開状態がまだ停止の記録) は、ずれと判定せず、削除する同期を出さない", model.airPlay.text)
    model.syncAirPlay()
    check(model.busy == nil && isOn() == [true, true], "AirPlay: 開始の直後に同期を呼んでも、設定を削除しない")
    model.settleSeconds = 0 // 待つ時間が過ぎたことにする (以降の確認は、待たずに判定させる)
    // V3R-3: 待つ時間が過ぎても、開始より前に書かれた停止の記録からは、削除する向きを決めない (従来は、ここで不一致と
    // 「設定を削除する」同期を出していた。待ちの終わりは、状態の確認の代わりにならない)
    check(!model.airPlay.mismatch && model.airPlay.syncTo == nil && model.airPlay.text.contains("現在は確認できない") && !model.airPlay.text.contains("待っている"),
          "V3R-3: 待つ時間を過ぎても停止の記録のまま → 「現在は確認できない」(削除する同期を出し直さない)", model.airPlay.text)
    model.refresh()
    model.syncAirPlay()
    check(model.busy == nil && isOn() == [true, true] && model.airPlay.syncTo == nil, "V3R-3: 待つ時間を過ぎたあとに同期を呼んでも、設定を削除しない")
    put(profile: "default", profiles: ["default"])
    model.refresh()
    check(!model.airPlay.mismatch && model.airPlay.syncTo == nil && model.airPlay.text.contains("オン"), "AirPlay: 動いていて設定オン → 一致", model.airPlay.text)
    // 再起動: 設定オンを保証する
    try? FileManager.default.removeItem(atPath: apLog)
    try! FileManager.default.removeItem(atPath: domains[1] + ".plist")
    model.perform(.restart)
    wait(model)
    check(calls().last == "restart" && isOn() == [true, true] && model.message.contains("オンにした"), "AirPlay: 再起動でも、設定を 2 か所ともオンにする", model.message)
    // 停止: 設定を削除する
    try? FileManager.default.removeItem(atPath: apLog)
    model.perform(.stop)
    wait(model)
    check(calls().last == "stop" && isOn() == [false, false] && apCalls().filter { $0.hasPrefix("killall") } == kills && !model.messageIsError && model.message.contains("オフにした") && model.airPlaySetting == .off, "AirPlay: 停止で、設定を 2 か所とも削除してヘルパーを再起動する", "\(model.message) \(apCalls())")
    // lovyanvpnctl が失敗したら、設定に触れない
    try? FileManager.default.removeItem(atPath: apLog)
    FileManager.default.createFile(atPath: failFlag, contents: nil)
    model.perform(.start)
    wait(model)
    check(model.messageIsError && model.message.contains("開始に失敗した") && model.message.contains("backend-test-failure") && apCalls().isEmpty && isOn() == [false, false], "AirPlay: 開始が失敗したら、設定にもヘルパーにも触れない", "\(model.message) \(apCalls())")
    try? FileManager.default.removeItem(atPath: failFlag)
    // 部分失敗: 開始は成功、設定は失敗 → 成功として流さず、その旨を出す
    FileManager.default.createFile(atPath: failWrite, contents: nil)
    model.setViewing(.status)   // V31R-1: ここまでの失敗は見たことにして、別のタブ (設定) を開いた状態で部分失敗を受ける
    let seenBeforePartial = !model.unseen.marked(.status)
    model.setViewing(.settings)
    model.perform(.start)
    wait(model)
    check(model.messageIsError && model.message.contains("開始は実行したが、AirPlay 連動の設定に失敗した") && model.message.contains("設定を書けなかった") && model.message.contains("defaults-test-failure") && isOn() == [false, false],
          "AirPlay: 開始は成功・設定は失敗 → 「実行したが、設定に失敗した」と出す (成功扱いにしない)", model.message)
    check(seenBeforePartial && model.unseen.marked(.status) && !model.unseen.marked(.settings), "見ていない失敗: 部分失敗 (開始は成功・設定は失敗) も、別のタブを開いていたら「状態」に印を付ける", "\(model.unseen)")
    model.setViewing(nil)
    // ずれの表示と同期: 動いているのに設定オフ
    put(profile: "default", profiles: ["default"])
    model.refresh()
    check(model.airPlay.mismatch && model.airPlay.syncTo == true && model.airPlay.text.contains("不一致"), "AirPlay: 動いているのに設定オフ → 不一致と、オンにする同期を出す", model.airPlay.text)
    let before = calls().count
    try? FileManager.default.removeItem(atPath: apLog)
    for _ in 0..<5 { model.refresh() }
    check(apCalls().isEmpty && calls().count == before && isOn() == [false, false], "AirPlay: ずれを見つけても、読み取りからは何も実行しない (同期は、ボタンを押したときだけ)")
    model.setViewing(.status)   // V31R-1: 前の失敗は見たことにして、「ログ」を開いた状態で同期の失敗を受ける
    let seenBeforeSync = !model.unseen.marked(.status)
    model.setViewing(.log)
    model.syncAirPlay()
    wait(model)
    check(model.messageIsError && model.message.contains("AirPlay 連動の同期に失敗した") && model.message.contains("設定を書けなかった") && model.airPlay.mismatch, "AirPlay: 同期の失敗を出し、不一致の表示は残る", model.message)
    check(seenBeforeSync && model.unseen.marked(.status) && !model.unseen.marked(.log), "見ていない失敗: AirPlay 連動の同期の失敗も、別のタブを開いていたら「状態」に印を付ける", "\(model.unseen)")
    model.setViewing(nil)
    try? FileManager.default.removeItem(atPath: failWrite)
    model.syncAirPlay()
    wait(model)
    check(!model.messageIsError && model.message.contains("設定をオンにした") && isOn() == [true, true] && calls().count == before && !model.airPlay.mismatch && model.airPlay.syncTo == nil, "AirPlay: 同期 (オンにする) は lovyanvpnctl を呼ばず、設定だけを合わせる", "\(model.message) \(calls())")
    // 一致しているときの同期は、何もしない
    try? FileManager.default.removeItem(atPath: apLog)
    model.syncAirPlay()
    check(model.busy == nil && apCalls().isEmpty, "AirPlay: 一致しているときは、同期を実行しない")
    // 停止を記録しているのに設定オン → 削除する同期
    put(state: "stopped", profile: "default", profiles: ["default"])
    model.refresh()
    check(model.airPlay.mismatch && model.airPlay.syncTo == false, "AirPlay: 停止の記録なのに設定オン → 不一致と、削除する同期を出す", model.airPlay.text)
    model.syncAirPlay()
    wait(model)
    check(!model.messageIsError && model.message.contains("オフにした") && isOn() == [false, false] && calls().count == before && !model.airPlay.mismatch, "AirPlay: 同期 (削除する)", model.message)
    // 状態を確認できない間は、ずれを判定せず、同期も出さない (公開側が古いだけで動いている場合に、設定を消さない)
    _ = runner.syncAirPlay(on: true)
    put(age: 120, profile: "default", profiles: ["default"])
    model.refresh()
    try? FileManager.default.removeItem(atPath: apLog)
    check(model.evaluation.health == .unknown && model.airPlaySetting == .on && !model.airPlay.mismatch && model.airPlay.syncTo == nil && model.airPlay.text.contains("判定しない"), "AirPlay: 状態を確認できない間は、ずれを判定しない", model.airPlay.text)
    model.syncAirPlay()
    check(model.busy == nil && apCalls().isEmpty, "AirPlay: 状態を確認できない間は、同期を実行しない")
    // 設定のファイルを読めない → 確認できない
    try! Data("garbage".utf8).write(to: URL(fileURLWithPath: plistPath))
    put(profile: "default", profiles: ["default"])
    model.refresh()
    check(model.airPlay.text.contains("確認できない") && !model.airPlay.mismatch && model.airPlay.syncTo == nil, "AirPlay: 設定のファイルを読めない → 「確認できない」(同期も出さない)", model.airPlay.text)
    // プロファイルの切り替え・設定の適用は、AirPlay の設定に触れない
    try? FileManager.default.removeItem(atPath: apLog)
    // (切り替えの反映待ちの間は設定を編集できないので、設定の適用を先に行う)
    put(endpoints: ["a.example:1"], profile: "default", profiles: ["default", "office"])
    model.refresh()
    let nBefore = calls().count
    model.beginEdit()
    model.applySettings()
    wait(model)
    model.switchProfile("office")
    wait(model)
    check(Array(calls().dropFirst(nBefore)) == ["set-endpoints a.example:1", "switch office"] && apCalls().isEmpty, "AirPlay: プロファイルの切り替えと設定の適用は、設定にもヘルパーにも触れない", "\(calls()) \(apCalls())")

    // V3R-3 (レビューの再現手順): 1 日前の停止の記録 + 設定オン → 削除する向きを出さない。開始が成功したあと、公開側が
    // 古い停止の記録のままでも、待ち (15 秒) が過ぎて削除する同期を出し直さない
    _ = runner.syncAirPlay(on: true)
    put(state: "stopped", age: 86400, profile: "default", profiles: ["default"])
    let old = AppModel(options: Options(statusPath: statusPath, runner: runner, airPlayPlistPath: plistPath), defaults: nil, initialAirPlayLinkEnabled: true)
    check(old.evaluation.health == .stopped && old.airPlaySetting == .on && !old.airPlay.mismatch && old.airPlay.syncTo == nil && old.airPlay.text.contains("現在は確認できない"),
          "V3R-3: 1 日前の停止の記録 + 設定オン → 削除する向きを出さない", old.airPlay.text)
    try? FileManager.default.removeItem(atPath: apLog)
    old.syncAirPlay()
    check(old.busy == nil && apCalls().isEmpty && isOn() == [true, true], "V3R-3: 1 日前の停止の記録では、同期を呼んでも設定を削除しない")
    old.perform(.start)
    wait(old)
    check(!old.messageIsError && old.airPlay.syncTo == nil && old.airPlay.text.contains("待っている"), "V3R-3: 開始の直後 (公開側は 1 日前の停止の記録のまま) は、待つ", old.airPlay.text)
    old.settleSeconds = 0   // 待ち (15 秒) が過ぎたことにする
    for _ in 0..<3 { old.refresh() }
    check(!old.airPlay.mismatch && old.airPlay.syncTo == nil && old.airPlay.text.contains("現在は確認できない"), "V3R-3: 開始のあと、待ちが過ぎても、古い停止の記録から削除する同期を出し直さない", old.airPlay.text)
    // 新しい停止の記録でも、開始より前に書かれたものなら同じ
    put(state: "stopped", age: 5, profile: "default", profiles: ["default"])
    old.refresh()
    check(old.airPlay.syncTo == nil && old.airPlay.text.contains("現在は確認できない"), "V3R-3: 開始より前に書かれた停止の記録 (5 秒前) でも、削除する同期を出さない", old.airPlay.text)
    try? FileManager.default.removeItem(atPath: apLog)
    old.syncAirPlay()
    check(old.busy == nil && apCalls().isEmpty && isOn() == [true, true], "V3R-3: その状態で同期を呼んでも、設定を削除しない")
    // 開始より後に書かれた新しい停止の記録 (開始したが、すぐ止まった) は、今の状態として読む
    put(state: "stopped", profile: "default", profiles: ["default"])
    old.refresh()
    check(old.airPlay.mismatch && old.airPlay.syncTo == false, "V3R-3: 開始より後に書かれた新しい停止の記録 → 削除する同期を出す", old.airPlay.text)
    // 停止の直後: 公開側が、まだ前の running → オンにする同期を出さない
    put(profile: "default", profiles: ["default"])
    old.refresh()
    old.settleSeconds = airPlaySettleSeconds
    old.perform(.stop)
    wait(old)
    check(old.airPlaySetting == .off && old.evaluation.health == .connected && old.airPlay.syncTo == nil && old.airPlay.text.contains("待っている"), "V3R-3: 停止の直後 (公開側は、まだ前の running) は、オンにする同期を出さない", old.airPlay.text)
    old.settleSeconds = 0
    check(old.airPlay.syncTo == nil && old.airPlay.text.contains("現在は確認できない"), "V3R-3: 停止のあと、待ちが過ぎても、前からの running からオンにする同期を出さない", old.airPlay.text)

    // V3R-2: 設定を読めない (代役の defaults が、理由を出して失敗する) → 停止は「オフにした」と言わず、同期も成功にしない
    let badDefaults = ap.appendingPathComponent("defaults-unreadable").path
    FileManager.default.createFile(atPath: badDefaults, contents: Data("#!/bin/sh\necho 'Could not read domain: I/O failure' >&2\nexit 2\n".utf8))
    chmod(badDefaults, 0o700)
    put(profile: "default", profiles: ["default"])
    let bad = AppModel(options: Options(statusPath: statusPath, runner: CtlRunner(path: fakeCtl, mode: .direct, airplay: AirPlayTools(defaults: badDefaults, killall: kPath, domains: domains)), airPlayPlistPath: plistPath), defaults: nil, initialAirPlayLinkEnabled: true)
    bad.perform(.stop)
    wait(bad)
    check(calls().last == "stop" && bad.messageIsError && bad.message.contains("停止は実行したが、AirPlay 連動の設定に失敗した") && bad.message.contains("設定を読めなかった") && bad.message.contains("I/O failure") && !bad.message.contains("オフにした"),
          "V3R-2: 停止に続く設定の読み取りが失敗 → 「オフにした」と言わず、理由つきの失敗を出す", bad.message)
    try! PropertyListSerialization.data(fromPropertyList: [airPlayKey: 1], format: .xml, options: 0).write(to: URL(fileURLWithPath: plistPath))
    put(state: "stopped", profile: "default", profiles: ["default"])
    bad.refresh()
    check(bad.airPlay.syncTo == false, "準備: 停止の記録 (停止より後) + 設定オン → 削除する同期が出る", bad.airPlay.text)
    bad.syncAirPlay()
    wait(bad)
    check(bad.messageIsError && bad.message.contains("AirPlay 連動の同期に失敗した") && bad.message.contains("設定を読めなかった") && bad.message.contains("I/O failure") && !bad.message.contains("オフにした") && bad.airPlay.mismatch,
          "V3R-2: 同期だけの経路で設定を読めない → 成功にせず、理由を出す (不一致の表示は残る)", bad.message)
}

// ---------------------------------------------------------------- V3R-1: 編集の内容・保存済みの値と、プロファイルの結び付け
// 設定の適用は、root 側の「今の有効なプロファイル」を書き換える (代役は、その時点の有効なプロファイルを active.log に残す)。
// 切り替えたあとのプロファイルを、切り替える前のプロファイルの値で書き換える経路が無いことを確かめる。
do {
    let names = ["a", "b"]
    // --- 経路 1 (接続先): 編集中に切り替えて、適用
    resetCalls(); setActive("a")
    put(endpoints: ["a.example:1"], profile: "a", profiles: names)
    let m = newModel()
    m.beginEdit()
    m.draftRows[0].host = "edited-a.example"
    check(m.draftKind == .endpoints && m.draftProfile == "a" && m.editBlockNote.isEmpty, "V3R-1: 編集の内容は、始めた時点のプロファイル (a) に結び付く")
    m.switchProfile("b")
    wait(m)
    check(calls() == ["switch b"] && !m.messageIsError && m.pendingSwitch.target == "b", "準備: a から b への切り替えが成功した", m.message)
    check(m.draftKind == nil && m.draftProfile == nil && m.message.contains("編集中だった設定の内容は破棄した"), "V3R-1 経路 1: 切り替えが成功したら、切り替える前のプロファイルの編集中の内容を無効にする (その旨を出す)", m.message)
    m.applySettings()
    wait(m)
    check(calls() == ["switch b"] && !activeCalls().contains { $0.contains("set-endpoints") }, "V3R-1 経路 1: 切り替えたあとに「適用」しても、何も実行しない (b を a の編集値で書き換えない)", "\(activeCalls())")
    // 切り替えの反映待ちの間は、切り替える前の公開値からの編集を始めさせない
    m.beginEdit()
    check(m.draftKind == nil && m.editBlockNote.contains("プロファイル b への切り替え") && m.editBlockNote.contains("編集できない"), "V3R-1: 切り替えの反映待ちの間は、編集を始められない (理由を出す)", m.editBlockNote)
    // 公開状態が b の名前になっても、切り替えの完了より前に書かれたもの・古いもの・停止の記録では、まだ編集させない
    for (name, write) in [("切り替えより前に書かれた running", { put(age: 3, endpoints: ["b.example:2"], profile: "b", profiles: names) }),
                          ("古い running", { put(age: 120, endpoints: ["b.example:2"], profile: "b", profiles: names) }),
                          ("停止の記録", { put(state: "stopped", endpoints: ["b.example:2"], profile: "b", profiles: names) })] as [(String, () -> Void)] {
        write()
        m.refresh()
        m.beginEdit()
        check(m.pendingSwitch.target == "b" && m.draftKind == nil && !m.editBlockNote.isEmpty, "V3R-1: 切り替えの反映を確認できない間 (\(name)) は、編集を始められない")
    }
    // 反映を確認したら、切り替えたあとのプロファイルの公開値から編集できる
    put(endpoints: ["b.example:2"], profile: "b", profiles: names)
    m.refresh()
    check(m.pendingSwitch.target == nil && m.editBlockNote.isEmpty, "準備: 切り替えの反映を確認した", m.switchNote)
    m.beginEdit()
    check(m.draftKind == .endpoints && m.draftBasis == .published && hosts(m) == ["b.example:2"] && m.draftProfile == "b", "V3R-1: 反映を確認したあとの編集の元は、切り替えたあとのプロファイルの公開値", "\(hosts(m))")
    m.draftRows[0].host = "edited-b.example"
    m.applySettings()
    wait(m)
    check(activeCalls().filter { $0.contains("set-endpoints") } == ["active=b args=set-endpoints edited-b.example:2"] && m.pending.profile == "b", "V3R-1: b で編集した値は、b に適用される (保存済みの値も b に結び付く)", "\(activeCalls())")

    // --- 経路 2 (接続先): 未反映の保存済みの値を抱えて切り替え → 読み直し → 新しい編集
    resetCalls(); setActive("a")
    put(endpoints: ["a.example:1"], profile: "a", profiles: names)
    let n = newModel()
    n.beginEdit()
    n.draftRows[0].host = "saved-a.example"
    n.applySettings()
    wait(n)
    check(activeCalls() == ["active=a args=set-endpoints saved-a.example:1"] && n.pending.profile == "a" && n.pendingNote.contains("プロファイル a の接続先: saved-a.example:1"), "準備: a に適用して、未反映の保存済みの値を持つ", n.pendingNote)
    n.beginEdit()
    check(n.draftBasis == .saved && hosts(n) == ["saved-a.example:1"], "V3R-1: 同じプロファイルの間は、再編集の元は保存済みの値 (AVR-1 は従来どおり)")
    n.cancelEdit()
    n.switchProfile("b")
    wait(n)
    check(n.pending.saved == nil && n.pendingNote.isEmpty && n.message.contains("保存済みで未反映だった設定の案内は消した"), "V3R-1 経路 2: 切り替えが成功したら、切り替える前のプロファイルの保存済みの値を持ち続けない", n.message)
    put(endpoints: ["b.example:2"], profile: "b", profiles: names)
    n.refresh()
    n.beginEdit()
    check(n.draftBasis == .published && hosts(n) == ["b.example:2"] && n.draftProfile == "b", "V3R-1 経路 2: 切り替えたあとの新しい編集の元は、b の公開値 (a の保存済みの値にならない)", "\(n.draftBasis) \(hosts(n))")
    n.applySettings()
    wait(n)
    check(activeCalls().last == "active=b args=set-endpoints b.example:2" && !activeCalls().contains { $0.hasPrefix("active=b") && $0.contains("saved-a.example") }, "V3R-1 経路 2: 適用しても、b を a の保存済みの値で書き換えない", "\(activeCalls())")

    // --- 失敗した切り替え: 編集中の内容も、保存済みの値も失わない
    resetCalls(); setActive("a")
    put(endpoints: ["a.example:1"], profile: "a", profiles: names)
    let f = newModel()
    f.beginEdit()
    f.draftRows[0].host = "kept-a.example"
    f.applySettings()
    wait(f)
    f.beginEdit()
    f.draftRows[0].host = "editing-a.example"
    FileManager.default.createFile(atPath: failFlag, contents: nil)
    f.switchProfile("b")
    wait(f)
    try? FileManager.default.removeItem(atPath: failFlag)
    check(f.messageIsError && f.pendingSwitch.target == nil && f.draftKind == .endpoints && hosts(f) == ["editing-a.example:1"] && f.draftProfile == "a" && f.draftBasis == .saved,
          "V3R-1: 切り替えに失敗したら、編集中の内容を失わない", "\(f.message) \(hosts(f))")
    check(f.pending.saved?.args == ["set-endpoints", "kept-a.example:1"] && f.pending.profile == "a" && f.editBlockNote.isEmpty, "V3R-1: 切り替えに失敗したら、保存済みの値も残る (編集も止めない)")
    f.applySettings()
    wait(f)
    check(activeCalls().last == "active=a args=set-endpoints editing-a.example:1" && !f.messageIsError, "V3R-1: 失敗した切り替えのあとの適用は、元のプロファイル (a) に届く", "\(activeCalls())")

    // --- このアプリの外 (CLI など) で切り替わった: 編集中の内容は書き換えないが、適用はしない
    resetCalls(); setActive("a")
    put(endpoints: ["a.example:1"], profile: "a", profiles: names)
    let c = newModel()
    c.beginEdit()
    c.draftRows[0].host = "kept-a.example"
    c.applySettings()
    wait(c)
    c.beginEdit()
    c.draftRows[0].host = "editing-a.example"
    setActive("b")
    put(endpoints: ["b.example:2"], profile: "b", profiles: names)
    c.refresh()
    check(c.draftKind == .endpoints && hosts(c) == ["editing-a.example:1"], "V3R-1: 外で切り替わっても、編集中の内容は、読み取りでは書き換えない")
    check(c.pending.saved == nil && c.pendingNote.isEmpty, "V3R-1: 新しい running が別のプロファイルを示したら、前のプロファイルの保存済みの値を捨てる", c.pendingNote)
    c.applySettings()
    wait(c)
    check(activeCalls().isEmpty && c.draftErrors.count == 1 && c.draftErrors[0].contains("プロファイル a") && c.draftErrors[0].contains("プロファイル b") && c.draftErrors[0].contains("適用しない") && c.draftKind == .endpoints,
          "V3R-1: 編集を始めたときと今でプロファイルが違えば、適用しない (理由を出し、何も実行しない)", "\(c.draftErrors) \(activeCalls())")
    c.cancelEdit()
    c.beginEdit()
    check(c.draftBasis == .published && hosts(c) == ["b.example:2"] && c.draftProfile == "b", "V3R-1: 編集し直すと、今のプロファイルの公開値が元になる")
    // 編集中に、公開状態からプロファイルの名前を読めなくなった場合も、適用しない
    removeStatus()
    c.refresh()
    c.applySettings()
    check(c.busy == nil && activeCalls().isEmpty && c.draftErrors.first?.contains("確認できない") == true, "V3R-1: 今のプロファイルを確認できない間は、適用しない", "\(c.draftErrors)")

    // --- 待ち受けポート (同じ形の 2 経路)
    resetCalls(); setActive("a")
    put(role: "responder", listen: ":47800", profile: "a", profiles: names)
    let l = newModel()
    l.beginEdit()
    l.draftPort = "47811"
    check(l.draftKind == .listen && l.draftProfile == "a", "V3R-1 待ち受けポート: 編集の内容は、始めた時点のプロファイルに結び付く")
    l.switchProfile("b")
    wait(l)
    check(l.draftKind == nil && l.message.contains("編集中だった設定の内容は破棄した"), "V3R-1 待ち受けポート 経路 1: 切り替えが成功したら、編集中のポートを無効にする", l.message)
    l.applySettings()
    wait(l)
    l.beginEdit()
    check(l.draftKind == nil && !activeCalls().contains { $0.contains("set-listen") }, "V3R-1 待ち受けポート 経路 1: 切り替えたあとに適用も、編集の開始もできない (b を a のポートで書き換えない)", "\(activeCalls())")

    resetCalls(); setActive("a")
    put(role: "responder", listen: ":47800", profile: "a", profiles: names)
    let l2 = newModel()
    l2.beginEdit()
    l2.draftPort = "47801"
    l2.applySettings()
    wait(l2)
    check(activeCalls() == ["active=a args=set-listen 47801"] && l2.pending.profile == "a", "準備: a に待ち受けポートを適用して、未反映の保存済みの値を持つ")
    l2.switchProfile("b")
    wait(l2)
    put(role: "responder", listen: ":50000", profile: "b", profiles: names)
    l2.refresh()
    l2.beginEdit()
    check(l2.pending.saved == nil && l2.draftKind == .listen && l2.draftBasis == .published && l2.draftPort == "50000" && l2.draftProfile == "b", "V3R-1 待ち受けポート 経路 2: 切り替えたあとの編集の元は、b の公開値 (a の保存済みのポートにならない)", "\(l2.draftBasis) \(l2.draftPort)")
    l2.applySettings()
    wait(l2)
    check(activeCalls().last == "active=b args=set-listen 50000" && !activeCalls().contains { $0.hasPrefix("active=b") && $0.contains("47801") }, "V3R-1 待ち受けポート 経路 2: 適用しても、b を a の保存済みのポートで書き換えない", "\(activeCalls())")
    // 失敗した切り替えでは、編集中のポートを失わない
    l2.beginEdit()
    l2.draftPort = "50001"
    FileManager.default.createFile(atPath: failFlag, contents: nil)
    l2.switchProfile("a")
    wait(l2)
    try? FileManager.default.removeItem(atPath: failFlag)
    check(l2.messageIsError && l2.draftKind == .listen && l2.draftPort == "50001" && l2.draftProfile == "b", "V3R-1 待ち受けポート: 切り替えに失敗したら、編集中のポートを失わない", l2.message)
}

// 連動なしの起動 (--test-ctl と同じ): 開始・停止は lovyanvpnctl だけ。同期は実行しない
do {
    resetCalls()
    put(profile: "default", profiles: ["default"])
    let model = newModel()
    model.perform(.start)
    wait(model)
    check(calls() == ["start"] && !model.messageIsError && model.message.hasPrefix("開始: 実行した") && !model.message.contains("AirPlay"), "連動なしの起動: 開始は lovyanvpnctl だけ (従来の表示)", model.message)
    model.settleSeconds = 0 // 操作の直後の待ちが過ぎたことにする
    check(model.airPlay.syncTo == true, "連動なしの起動: ずれの表示は出る (設定のファイルが無い = オフ)")
    model.airPlayLinkEnabled = true
    model.syncAirPlay()
    wait(model)
    check(model.messageIsError && model.message.contains("実行しない") && calls() == ["start"], "連動なしの起動: 同期は実行しない", model.message)
}

// ---------------------------------------------------------------- v3.1: 結果を出すタブと、「ログ」のタブの内容
do {
    resetCalls()
    try? FileManager.default.removeItem(atPath: failFlag)
    put(endpoints: ["a.example:1", "b.example:2"], profile: "default", profiles: ["default", "office"])
    let model = newModel()
    check(model.messageTab == .status && model.logText == nil && model.logReadAt == nil, "タブ: 起動直後は、結果の出し先が「状態」で、記録は未読み込み")
    // 「ログ」: 読んだ内容はタブに出す (別ウインドウではなく、画面の状態に持つ)
    model.showLog()
    check(model.busy != nil && model.messageTab == .log, "ログ: 実行中の時点で、結果の出し先は「ログ」")
    wait(model)
    check(calls() == ["log \(AppModel.logLines)"] && AppModel.logLines == 200, "ログ: 渡す引数は log と行数 200", "\(calls())")
    check(model.logText?.contains("設定を書き換えた") == true && model.logReadAt != nil && model.message.isEmpty && !model.messageIsError, "ログ: 読めた内容と時刻を持ち、結果の欄は空", "\(model.logText ?? "nil") / \(model.message)")
    let firstText = model.logText, firstAt = model.logReadAt
    FileManager.default.createFile(atPath: failFlag, contents: nil)
    model.showLog()
    wait(model)
    check(model.messageIsError && model.messageTab == .log && model.message.contains("記録を読めない") && model.message.contains("backend-test-failure"), "ログ: 失敗の理由は「ログ」のタブに出す", model.message)
    check(model.logText == firstText && model.logReadAt == firstAt, "ログ: 読み直しに失敗しても、前に読めた内容と時刻は残す")
    try? FileManager.default.removeItem(atPath: failFlag)
    // 下書きは、別のタブの操作で失われない (タブの切り替え自体は、画面の状態に触れない)
    model.beginEdit()
    model.draftRows[0].host = "draft.example"
    model.showLog()
    wait(model)
    check(model.draftKind == .endpoints && hosts(model) == ["draft.example:1", "b.example:2"] && model.draftProfile == "default", "下書き: 「ログ」の読み込みを挟んでも、設定の編集中の内容は残る", "\(hosts(model))")
    model.perform(.restart)
    check(model.messageTab == .status, "開始/停止/再起動: 結果の出し先は「状態」")
    wait(model)
    check(model.messageTab == .status && model.message.contains("再起動: 実行した") && model.draftKind == .endpoints && hosts(model) == ["draft.example:1", "b.example:2"], "下書き: 「状態」の操作を挟んでも、設定の編集中の内容は残る", "\(model.message) \(hosts(model))")
    model.beginAddProfile()
    model.profileNameDraft = "home"
    model.loadProfileJSON("{\"x\": 1}")
    model.applySettings()
    check(model.busy != nil && model.messageTab == .settings, "設定の適用: 実行中の時点で、結果の出し先は「設定」")
    wait(model)
    check(model.messageTab == .settings && !model.messageIsError && model.message.contains("成功した") && model.message.contains("「状態」タブの「再起動」ボタン"), "設定の適用: 結果は「設定」のタブに出し、再起動のボタンの場所 (「状態」タブ) を案内する", model.message)
    check(model.profileEdit == .add && model.profileNameDraft == "home" && model.profileJSON == "{\"x\": 1}", "下書き: 「設定」の操作を挟んでも、プロファイルの追加の入力は残る")
    model.cancelProfileEdit()
    // 入力の検査で弾いた適用は、「設定」のタブの欄 (draftErrors) に理由を出す
    model.beginEdit()
    model.draftRows[0].port = "0"
    let before = calls().count
    model.applySettings()
    check(model.busy == nil && !model.draftErrors.isEmpty && calls().count == before, "設定の適用: 弾いた理由は、編集の欄 (「設定」のタブ) に出す", "\(model.draftErrors)")
    model.cancelEdit()
    // プロファイルの操作・AirPlay 連動の同期は「状態」
    model.switchProfile("office")
    check(model.busy != nil && model.messageTab == .status, "プロファイルの切り替え: 結果の出し先は「状態」")
    wait(model)
    check(model.messageTab == .status && calls().last == "switch office", "プロファイルの切り替え: 結果は「状態」のタブ", model.message)
    model.settleSeconds = 0
    model.showLog()
    wait(model)
    check(model.messageTab == .log, "準備: 結果の出し先が「ログ」")
    if model.airPlay.syncTo != nil {
        model.airPlayLinkEnabled = true
        model.syncAirPlay()
        check(model.messageTab == .status, "AirPlay 連動の同期: 結果の出し先は「状態」")
        wait(model)
        check(model.messageTab == .status && !model.message.isEmpty, "AirPlay 連動の同期: 結果は「状態」のタブ", model.message)
    } else {
        check(false, "準備: AirPlay 連動のずれが出ていない (同期の結果の出し先を確かめられない)", model.airPlay.text)
    }
    model.beginAddProfile()
    model.profileNameDraft = "BAD NAME"
    model.applyProfileEdit()
    check(model.busy == nil && !model.profileErrors.isEmpty && model.profileEdit == .add, "プロファイルの追加: 弾いた理由は、入力の欄 (「状態」のタブ) に出す", "\(model.profileErrors)")
}

// ---------------------------------------------------------------- V31R-1: 別のタブを開いている間・パネルを閉じている間に届いた失敗
do {
    resetCalls()
    try? FileManager.default.removeItem(atPath: failFlag)
    put(endpoints: ["a.example:1", "b.example:2"], profile: "default", profiles: ["default", "office"])
    /// タブの見出し (画面と同じ関数で作る。AirPlay 連動の不一致は、ここでは無いものとする)
    func labels(_ model: AppModel) -> String {
        PanelTab.allCases.map { panelTabLabel($0, attention: panelTabAttention($0, airPlayMismatch: false, unseen: model.unseen)) }.joined(separator: "|")
    }
    let model = newModel()
    check(model.viewing == nil && labels(model) == "状態|設定|ログ", "見ていない失敗: 起動直後は、印が無い", labels(model))

    // (e) 成功では、別のタブを開いていても印を出さない
    model.setViewing(.status)
    model.perform(.restart)
    model.setViewing(.settings)
    wait(model)
    check(!model.messageIsError && model.messageTab == .status && labels(model) == "状態|設定|ログ", "見ていない失敗 (e): 成功の結果は、別のタブを開いていても印を出さない", "\(labels(model)) \(model.message)")

    // (a) 「状態」で開始 → 実行中に「設定」へ移る → 失敗 (レビューの再現 1)
    FileManager.default.createFile(atPath: failFlag, contents: nil)
    model.setViewing(.status)
    model.perform(.start)
    check(model.busy != nil, "準備: 開始を実行中")
    model.setViewing(.settings)
    wait(model)
    check(model.messageIsError && model.messageTab == .status && model.message.contains("開始に失敗した"), "見ていない失敗 (a): 結果の本文は、所属のタブ (状態) のまま", model.message)
    check(labels(model) == "状態 ⚠|設定|ログ", "見ていない失敗 (a): 実行中に別のタブへ移って失敗したら、所属のタブの見出しに印が付く", labels(model))
    // (d) 所属のタブを開くと、印が消える (結果の本文は残る)
    model.setViewing(.status)
    check(labels(model) == "状態|設定|ログ" && model.message.contains("開始に失敗した") && model.unseen.carriedNote(.status) == nil, "見ていない失敗 (d): 所属のタブを開くと、印が消える (本文は残る)", labels(model))
    // 開いているタブで受けた失敗には、印を付けない
    model.perform(.start)
    wait(model)
    check(model.messageIsError && labels(model) == "状態|設定|ログ", "見ていない失敗: 開いているタブで受けた失敗には、印を付けない", labels(model))

    // (a) 「ログ」で読み取り → 実行中に「状態」へ移る → 失敗 (レビューの再現 2)
    model.setViewing(.log)
    model.showLog()
    model.setViewing(.status)
    wait(model)
    check(model.messageIsError && model.messageTab == .log && labels(model) == "状態|設定|ログ ⚠", "見ていない失敗 (a): 記録の読み取りの失敗も、別のタブへ移っていたら「ログ」に印が付く", labels(model))
    // (b) パネルを閉じて開き直す (開くのは「状態」)。見ていない「ログ」の印は残る
    model.setViewing(nil)
    check(labels(model) == "状態|設定|ログ ⚠", "見ていない失敗 (b): パネルを閉じても、印は残る", labels(model))
    model.setViewing(panelTabOnOpen(current: .status, editingSettings: false))
    check(model.viewing == .status && labels(model) == "状態|設定|ログ ⚠", "見ていない失敗 (b): 開き直しても (開くのは「状態」)、見ていない「ログ」の印は残る", labels(model))
    model.setViewing(.settings)
    check(labels(model) == "状態|設定|ログ ⚠", "見ていない失敗: 所属でないタブを開いても、印は消えない", labels(model))

    // (c) 見ていない失敗がある状態で、次の操作を始める。結果の文は 1 つなので消えるが、失敗の文は写して残し、印も残す
    try? FileManager.default.removeItem(atPath: failFlag)
    model.setViewing(.status)
    model.perform(.restart)
    check(model.busy != nil && model.message.isEmpty && labels(model) == "状態|設定|ログ ⚠", "見ていない失敗 (c): 次の操作を始めても、印は残る", labels(model))
    check(model.unseen.carriedNote(.log)?.contains("記録を読めない") == true && model.unseen.carriedNote(.log)?.contains("backend-test-failure") == true && model.unseen.carriedNote(.status) == nil,
          "見ていない失敗 (c): 次の操作を始めても、見ていない失敗の文は、所属のタブ (ログ) に残る", model.unseen.carriedNote(.log) ?? "nil")
    wait(model)
    check(!model.messageIsError && model.messageTab == .status && model.message.contains("再起動: 実行した") && labels(model) == "状態|設定|ログ ⚠" && model.unseen.carriedNote(.log) != nil,
          "見ていない失敗 (c): 次の操作が成功しても、前の見ていない失敗の印と文は残る", "\(labels(model)) \(model.message)")
    // 同じタブの次の操作 (成功) でも、消えない
    model.showLog()
    wait(model)
    check(!model.messageIsError && model.logText != nil && labels(model) == "状態|設定|ログ ⚠" && model.unseen.carriedNote(.log)?.contains("記録を読めない") == true,
          "見ていない失敗 (c): 同じタブの次の操作が成功しても、見ていない失敗の印と文は残る", labels(model))
    // (d) 所属のタブを開くと印が消える。写した文は、次の操作が始まるまで出し続け、次の操作で消える
    model.setViewing(.log)
    check(labels(model) == "状態|設定|ログ" && model.unseen.carriedNote(.log)?.contains("記録を読めない") == true, "見ていない失敗 (d): 所属のタブを開くと印が消え、写した文は読める", labels(model))
    model.showLog()
    wait(model)
    check(model.unseen.carriedNote(.log) == nil && labels(model) == "状態|設定|ログ", "見ていない失敗 (d): 見たあとの写しは、次の操作が始まると消える", model.unseen.carriedNote(.log) ?? "nil")

    // パネルを閉じている間に届いた失敗 (管理者の確認が前面に出て、パネルが閉じた場合など)
    FileManager.default.createFile(atPath: failFlag, contents: nil)
    model.beginEdit()
    model.draftRows[0].host = "draft.example"
    model.setViewing(.settings)
    model.applySettings()
    model.setViewing(nil)
    wait(model)
    check(model.messageIsError && model.messageTab == .settings && labels(model) == "状態|設定 ⚠|ログ", "見ていない失敗: パネルを閉じている間に届いた設定の適用の失敗は、「設定」に印が付く", labels(model))
    check(model.draftKind == .endpoints && hosts(model) == ["draft.example:1", "b.example:2"], "見ていない失敗: 編集中の内容は残る", "\(hosts(model))")
    // 設定の編集中なので、開き直すと「設定」が開く → 見たことになる
    model.setViewing(panelTabOnOpen(current: .settings, editingSettings: model.draftKind != nil))
    check(labels(model) == "状態|設定|ログ" && model.message.contains("に失敗した"), "見ていない失敗: 開き直して所属のタブが開いたら、印が消える", labels(model))
    // 2 つのタブに、見ていない失敗が同時にある。片方を開いても、もう片方は残る
    model.setViewing(nil)
    model.applySettings()
    wait(model)
    model.showLog()
    wait(model)
    check(labels(model) == "状態|設定 ⚠|ログ ⚠" && model.unseen.carriedNote(.settings)?.contains("に失敗した") == true && model.messageTab == .log, "見ていない失敗: 2 つのタブに同時にあれば、両方に印が付く (前の文は写して残す)", labels(model))
    model.setViewing(.log)
    check(labels(model) == "状態|設定 ⚠|ログ", "見ていない失敗: 片方のタブを開いても、もう片方の印は残る", labels(model))
    model.cancelEdit()
    // プロファイルの操作の失敗も、別のタブを開いていたら「状態」に印が付く
    model.setViewing(.status)
    model.setViewing(.settings)
    let beforeSwitch = labels(model)
    model.switchProfile("office")
    wait(model)
    check(beforeSwitch == "状態|設定|ログ" && model.messageIsError && model.messageTab == .status && labels(model) == "状態 ⚠|設定|ログ", "見ていない失敗: プロファイルの切り替えの失敗も、別のタブを開いていたら「状態」に印が付く", "\(beforeSwitch) → \(labels(model))")
    try? FileManager.default.removeItem(atPath: failFlag)
}

// ---------------------------------------------------------------- v3.2: ウィンドウの状態と、見ているタブ (Core の panelViewing を通す。AppDelegate と同じ呼び方)
do {
    resetCalls()
    FileManager.default.createFile(atPath: failFlag, contents: nil)
    put(endpoints: ["a.example:1", "b.example:2"], profile: "default", profiles: ["default", "office"])
    func labels(_ model: AppModel) -> String {
        PanelTab.allCases.map { panelTabLabel($0, attention: panelTabAttention($0, airPlayMismatch: false, unseen: model.unseen)) }.joined(separator: "|")
    }
    let model = newModel()
    /// ウィンドウの状態を、AppDelegate と同じ関数を通して伝える
    func window(shown: Bool, miniaturized: Bool, tab: PanelTab) { model.setViewing(panelViewing(shown: shown, miniaturized: miniaturized, tab: tab)) }

    // 表示されている (前面かどうかは問わない) 間に、選んでいるタブへ届いた失敗は、見たことになる
    window(shown: true, miniaturized: false, tab: .status)
    model.perform(.start)
    wait(model)
    check(model.viewing == .status && model.messageIsError && labels(model) == "状態|設定|ログ", "ウィンドウ: 表示されている間に、選んでいるタブへ届いた失敗には、印を付けない", labels(model))
    // 最小化している間に届いた失敗は、見ていない。戻すと、選んでいるタブを見たことになる
    model.perform(.start)
    window(shown: true, miniaturized: true, tab: .status)
    wait(model)
    check(model.viewing == nil && model.messageIsError && labels(model) == "状態 ⚠|設定|ログ", "ウィンドウ: 最小化している間に届いた失敗には、選んでいたタブでも印を付ける", labels(model))
    window(shown: true, miniaturized: false, tab: .status)
    check(model.viewing == .status && labels(model) == "状態|設定|ログ", "ウィンドウ: 最小化から戻すと、選んでいるタブの印が消える", labels(model))
    // 閉じている間に届いた失敗は、見ていない。開き直しても、選んでいるタブが別なら残り、そのタブを選ぶと消える
    model.showLog()
    window(shown: false, miniaturized: false, tab: .log)
    wait(model)
    check(model.viewing == nil && model.messageTab == .log && labels(model) == "状態|設定|ログ ⚠", "ウィンドウ: 閉じている間に届いた失敗には、選んでいたタブでも印を付ける", labels(model))
    window(shown: true, miniaturized: false, tab: panelTabOnOpen(current: .log, editingSettings: false))
    check(model.viewing == .status && labels(model) == "状態|設定|ログ ⚠", "ウィンドウ: 開き直しても (開くのは「状態」)、見ていない「ログ」の印は残る", labels(model))
    window(shown: true, miniaturized: true, tab: .log)
    check(model.viewing == nil && labels(model) == "状態|設定|ログ ⚠", "ウィンドウ: 最小化している間は、タブが選ばれていても、印は消えない", labels(model))
    window(shown: true, miniaturized: false, tab: .log)
    check(model.viewing == .log && labels(model) == "状態|設定|ログ", "ウィンドウ: 表示されている間に、そのタブを選ぶと、印が消える", labels(model))
    try? FileManager.default.removeItem(atPath: failFlag)
}

// ---------------------------------------------------------------- リモートマイク: 既定オフ・テストモード隔離・仮想機器限定
do {
    put(endpoints: ["a.example:1"], profile: "default", profiles: ["default"])
    let model = newModel()
    check(!model.remoteMicActive && !model.remoteMicStandby && model.remoteMicState == .idle, "リモートマイク: 既定オフで開始・待機しない")
    check(!model.remoteMicAutoReceive && !model.remoteMicHotKeyEnabled && model.remoteMicAutoStop, "リモートマイク: 自動受信・ショートカットは既定オフ、自動停止は既定オン")
    check(model.generateRemoteMicKey() == nil && model.remoteMicKeyFingerprint == nil, "リモートマイク: テストモード (.direct) では鍵生成・ファイル書込を拒否")
    let validHex = RemoteMicKey.generate().hexString
    check(!model.saveRemoteMicKey(hex: validHex) && model.remoteMicKeyFingerprint == nil, "リモートマイク: テストモード (.direct) では鍵保存を拒否")
    model.startRemoteMic()
    if case .error(let msg) = model.remoteMicState {
        check(msg.contains("テストモード") && !model.remoteMicActive, "リモートマイク: テストモード (.direct) では開始を拒否", msg)
    } else {
        check(false, "リモートマイク: テストモード (.direct) ではエラー状態になるべき", "\(model.remoteMicState)")
    }
    model.startRemoteMicStandby()
    if case .error(let msg) = model.remoteMicState {
        check(msg.contains("テストモード") && !model.remoteMicStandby, "リモートマイク: テストモード (.direct) では自動連動待機を拒否", msg)
    } else {
        check(false, "リモートマイク: テストモード (.direct) では待機もエラー状態になるべき", "\(model.remoteMicState)")
    }
    model.remoteMicAutoReceive = true
    model.refresh()
    check(!model.remoteMicStandby && !model.remoteMicActive, "リモートマイク: テストモード (.direct) では自動受信待機も起動しない")
    let devs = RemoteMicAudioDevices.listVirtualLoopbackDevices()
    check(devs.allSatisfy { $0.isVirtual }, "リモートマイク: 候補一覧に物理機器が含まれない")
}

try? FileManager.default.removeItem(at: tmp)
print("")
print("結果: ok=\(okCount) FAIL=\(ngCount)")
exit(ngCount == 0 ? 0 : 1)
