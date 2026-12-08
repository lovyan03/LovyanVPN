import AppKit

// LovyanVPN: lovyanvpn の状態をメニューバーに出し、開始・停止・再起動と記録の表示を行う常駐アプリ。
// 状態の読み取りと解釈は Sources/Core/PublicStatus.swift、lovyanvpnctl の実行は Sources/Core/Ctl.swift。
//
// 引数 (どれも確認・試験用。通常は付けない):
//   --status-path FILE   公開用の状態ファイルの場所を変える
//   --test-ctl FILE      lovyanvpnctl の代わりに FILE を、管理者の確認なしで直接実行する (root にはならない)
//   --dump               画面を出さず、状態を 1 回読んで解釈を標準出力に出して終わる
//   --check-endpoints 値  --dump と併せて: 接続先の一覧 (カンマ区切り) を検査し、結果と、実行する引数を出す (実行はしない)
//   --check-listen 値     --dump と併せて: 待ち受けのポートを検査し、結果と、実行する引数を出す (実行はしない)
//   --check-profile-name 値  --dump と併せて: プロファイルの名前を検査し、結果と、切り替えで実行する引数を出す (実行はしない)
//   --airplay-plist FILE  AirPlay の設定値を読むファイルの場所を変える (読むだけ)
//   --dump-layout         画面を出さず、パネルのタブの構成 (どの欄がどのタブに出るか) と、各タブの高さの実測、既定の大きさでのスクロールの数を出して終わる
//   --layout-png DIR      --dump-layout と併せて: 測った各タブの絵 (PNG) を DIR に置く (目で確かめるため)
//   --show-scripts        画面を出さず、管理者の確認を挟んで実行する固定のコマンド (開始・停止・再起動・同期) を出して終わる (実行はしない)
// --test-ctl で起動したときは、AirPlay 連動の設定の書き換え (defaults・killall) を行わない。

struct Options {
    var statusPath = defaultStatusPath
    var runner = CtlRunner()
    var dump = false
    var checkEndpoints: String?
    var checkListen: String?
    var checkProfileName: String?
    var airPlayPlistPath = defaultAirPlayPlistPath
    var showScripts = false
    var dumpLayout = false
    var layoutPNGDir: String?

    static func parse(_ args: [String]) -> Options {
        var o = Options()
        var i = 1
        while i < args.count {
            switch args[i] {
            case "--status-path" where i + 1 < args.count:
                o.statusPath = args[i + 1]; i += 1
            case "--test-ctl" where i + 1 < args.count:
                o.runner = CtlRunner(path: args[i + 1], mode: .direct); i += 1
            case "--check-endpoints" where i + 1 < args.count:
                o.checkEndpoints = args[i + 1]; i += 1
            case "--check-listen" where i + 1 < args.count:
                o.checkListen = args[i + 1]; i += 1
            case "--check-profile-name" where i + 1 < args.count:
                o.checkProfileName = args[i + 1]; i += 1
            case "--airplay-plist" where i + 1 < args.count:
                o.airPlayPlistPath = args[i + 1]; i += 1
            case "--dump":
                o.dump = true
            case "--show-scripts":
                o.showScripts = true
            case "--layout-png" where i + 1 < args.count:
                o.layoutPNGDir = args[i + 1]; i += 1
            case "--dump-layout":
                o.dumpLayout = true
            default:
                break // Finder や launchd が付ける引数は読み飛ばす
            }
            i += 1
        }
        return o
    }
}

let options = Options.parse(CommandLine.arguments)
if options.showScripts {
    // 製品が root で実行するコマンドそのもの (同じ関数で作る)。利用者の入力は入らない
    for a in CtlAction.allCases {
        print("\(a.rawValue)=\(ctlShellCommand(path: defaultCtlPath, args: [a.rawValue], then: airPlayShell(.system, on: a != .stop)))")
    }
    print("sync-on=\(airPlayShell(.system, on: true))")
    print("sync-off=\(airPlayShell(.system, on: false))")
    exit(0)
}
if options.dumpLayout {
    dumpLayout(options)
    exit(0)
}
if options.dump {
    let ev = evaluate(readStatusSource(path: options.statusPath), now: Date())
    print("health=\(ev.health.rawValue)")
    print("headline=\(ev.headline)")
    if !ev.detail.isEmpty { print("detail=\(ev.detail)") }
    for r in panelRows(ev) { print("\(r.label)=\(r.value)") }
    // 設定の欄 (画面と同じ関数で作る)
    let info = settingsInfo(ev)
    for r in settingsRows(info) { print("設定.\(r.label)=\(r.value)") }
    if !info.note.isEmpty { print("設定.表示できない=\(info.note)") }
    switch info.editable {
    case .endpoints?: print("設定.編集=set-endpoints")
    case .listen?: print("設定.編集=set-listen")
    case nil: print("設定.編集=不可")
    }
    // 編集した値の検査と、適用で実行する引数 (画面の「適用」と同じ関数で作る。ここでは実行しない)
    func showCheck(_ name: String, _ result: Result<CtlSetting, SettingsRejection>) {
        switch result {
        case .success(let setting):
            print("\(name).検査=通った")
            print("\(name).実行する引数=\(setting.args.joined(separator: " "))")
            print("\(name).許可リスト=\(ctlArgsAllowed(setting.args) ? "通る" : "通らない")")
        case .failure(let r):
            print("\(name).検査=弾いた")
            for why in r.reasons { print("\(name).理由=\(why)") }
        }
    }
    if let v = options.checkEndpoints { showCheck("接続先", validateEndpointArgument(v).map { .endpoints($0) }) }
    if let v = options.checkListen { showCheck("待ち受けポート", validateListenPort(v).map { .listen($0) }) }
    // プロファイルの欄 (画面と同じ関数で作る)
    let pinfo = profilesInfo(ev)
    print("プロファイル.動作中=\(pinfo.running ?? "(不明)")")
    for r in profileRows(pinfo, ev, pendingTarget: nil) {
        print("プロファイル.\(r.name)=\(r.mark.isEmpty ? "-" : r.mark) 切り替え=\(r.canSwitch ? "可" : "不可") 削除=\(r.canRemove ? "可" : "不可")")
    }
    if !pinfo.note.isEmpty { print("プロファイル.補足=\(pinfo.note.replacingOccurrences(of: "\n", with: " / "))") }
    if let v = options.checkProfileName {
        switch validateProfileName(v) {
        case .success(let n):
            let args = ProfileOp.switchTo(n).args
            print("プロファイルの名前.検査=通った")
            print("プロファイルの名前.実行する引数=\(args.joined(separator: " "))")
            print("プロファイルの名前.許可リスト=\(ctlArgsAllowed(args) ? "通る" : "通らない")")
        case .failure(let r):
            print("プロファイルの名前.検査=弾いた")
            for why in r.reasons { print("プロファイルの名前.理由=\(why)") }
        }
    }
    // AirPlay 連動の欄 (画面と同じ関数で作る)
    let ap = readAirPlaySetting(path: options.airPlayPlistPath)
    let link = airPlayLink(ev, setting: ap, now: Date())
    switch ap {
    case .on: print("AirPlay.設定=on")
    case .off: print("AirPlay.設定=off")
    case .unknown: print("AirPlay.設定=unknown")
    }
    print("AirPlay.連動=\(link.text)")
    print("AirPlay.同期=\(link.syncTo.map { $0 ? "on" : "off" } ?? "なし")")
    exit(0)
}

let app = NSApplication.shared
let delegate = AppDelegate(options: options)
app.delegate = delegate
app.setActivationPolicy(.accessory) // Dock に出さない (Info.plist の LSUIElement と同じ。直接起動したときのため)
app.run()
