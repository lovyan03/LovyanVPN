// lovyanvpn は Noise + 素の UDP で暗号化した macOS 向け L2 トンネルのツール。
//
//	keygen       この端末の中で鍵ペアを作り、設定ディレクトリに保存する (表示するのは公開鍵だけ)
//	setpeer      相手の公開鍵と宛先候補を設定に書く
//	tune         鍵以外の設定値 (ポート・時間など) を書き換える
//	pubkey       自機の公開鍵を表示する
//	check        設定と鍵を検証し、鍵以外の要点を表示する (-etc で、常駐用の設定の有効なプロファイルを調べる)
//	run          トンネルを動かす (root。feth の対 + BPF + UDP)
//	serve        常駐用にトンネルを動かす (root。LaunchDaemon から起動する。残骸の回収 → run、状態 JSON と記録をファイルへ。-pub で公開用の状態ファイルも)
//	vserve       serve の仮想版 (feth を使わない。テスト用。root 不要)
//	status       serve が書いた状態 JSON を読んで表示する
//	set-endpoints  有効なプロファイルの接続先を書き換える (initiator。lovyanvpnctl set-endpoints が root で呼ぶ。反映は再起動後)
//	set-listen     有効なプロファイルの待ち受けのポートを書き換える (responder。lovyanvpnctl set-listen が root で呼ぶ。反映は再起動後)
//	set-mtu        有効なプロファイルの MTU を書き換える (initiator。lovyanvpnctl set-mtu が root で呼ぶ。反映は再起動後)
//	profiles       常駐用の設定のプロファイルの一覧と、有効なものを表示する
//	switch         有効なプロファイルを切り替える (lovyanvpnctl switch が root で呼び、続けて再起動する)
//	add-profile    プロファイルを足す (内容は標準入力の JSON)      remove-profile  プロファイルを消す
//	rename-profile プロファイルの名前を変える
//	migrate-profiles  移行前の設定 (config.json) をプロファイル方式へ移す (install.sh が呼ぶ)
//	pathcheck    導入先の経路が管理者だけのものかを調べる (install.sh / uninstall.sh が、書く・消す前に使う。何も変えない)
//	vpeer        feth を使わない仮想の相手としてトンネルを動かす (単機テスト用。root 不要)
//	probe        ハンドシェイクだけを試す (成立=0 / 不成立=1。稼働中のトンネルには影響しない)
//	reclaim      前回の残りの feth と所有記録を回収する (root。所有者の死亡を確認できたものだけ)
//	perf-server  TCP の速度測定の受け口          perf-client  TCP の速度測定
//	ctl-server   テスト用の合図の受け口          ctl-client   テスト用の合図を送る
//	udp-flood    UDP を送り続ける (単機テストの速度用)
//	pcapscan     取り込みファイルの中にバイト列が現れる回数を数える (平文が見えないことの確認用)
package main

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"lovyanvpn/internal/perf"
)

const version = "stage1-22"

// srcHash はビルド時に scripts/build.sh が埋めるソースのハッシュ (どのソースから作ったバイナリかを記録に残すため)。
var srcHash = "unknown"

// 記録の出し先と時刻の書式。serve は、日付つきでファイル (serveLog) へ出すように差し替える。
var (
	logMu    sync.Mutex
	logOut   io.Writer = os.Stdout
	logStamp           = "15:04:05.000"
	// 記録を書けなかった回数と、最後の失敗 (serve が状態 JSON の log に出す)。
	logWriteErrs uint64
	logLastErr   string
	logLastErrAt time.Time
)

// logErrEcho は、記録を書けなかったことを標準エラーへも出す回数の上限 (serve では launchd.log に出る。
// そちらは大きさを切り替える仕組みが無いので、失敗が続いても出すのは最初の数回だけ)。
const logErrEcho = 3

func logf(format string, args ...any) {
	logMu.Lock()
	defer logMu.Unlock()
	now := time.Now()
	if _, err := fmt.Fprintf(logOut, "%s %s\n", now.Format(logStamp), fmt.Sprintf(format, args...)); err != nil {
		logWriteErrs++
		logLastErr, logLastErrAt = "書き込み: "+err.Error(), now
		if logWriteErrs <= logErrEcho && logOut != io.Writer(os.Stdout) {
			fmt.Fprintf(os.Stderr, "%s 記録を書けない (%d 回目): %v\n", now.Format(logStamp), logWriteErrs, err)
		}
	}
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: lovyanvpn keygen|setpeer|tune|pubkey|check|run|serve|vserve|status|set-endpoints|set-listen|set-mtu|profiles|switch|add-profile|remove-profile|rename-profile|migrate-profiles|pathcheck|vpeer|probe|reclaim|perf-server|perf-client|ctl-server|ctl-client|udp-flood|l2gen|pcapscan|version [flags]")
		os.Exit(2)
	}
	perf.Logf = logf
	args := os.Args[2:]
	rc := 2
	switch os.Args[1] {
	case "keygen":
		rc = cmdKeygen(args)
	case "setpeer":
		rc = cmdSetPeer(args)
	case "tune":
		rc = cmdTune(args)
	case "pubkey":
		rc = cmdPubkey(args)
	case "check":
		rc = cmdCheck(args)
	case "run":
		rc = cmdRun(args)
	case "serve":
		rc = cmdServe(args, false)
	case "vserve":
		rc = cmdServe(args, true)
	case "status":
		rc = cmdStatus(args)
	case "set-endpoints", "set-listen", "set-mtu":
		rc = cmdSetConf(os.Args[1], args)
	case "profiles", "switch", "add-profile", "remove-profile", "rename-profile", "migrate-profiles":
		rc = cmdProfile(os.Args[1], args)
	case "pathcheck":
		rc = cmdPathCheck(args)
	case "l2gen":
		rc = cmdL2Gen(args)
	case "vpeer":
		rc = cmdVPeer(args)
	case "probe":
		rc = cmdProbe(args)
	case "reclaim":
		rc = cmdReclaim(args)
	case "perf-server":
		rc = perf.CmdServer(args)
	case "perf-client":
		rc = perf.CmdClient(args)
	case "ctl-server":
		rc = cmdCtlServer(args)
	case "ctl-client":
		rc = cmdCtlClient(args)
	case "udp-flood":
		rc = cmdUDPFlood(args)
	case "pcapscan":
		rc = cmdPcapScan(args)
	case "version":
		fmt.Printf("%s src=%s\n", version, srcHash)
		rc = 0
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", os.Args[1])
	}
	os.Exit(rc)
}
