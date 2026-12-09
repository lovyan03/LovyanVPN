package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"lovyanvpn/internal/config"
	"lovyanvpn/internal/feth"
	"lovyanvpn/internal/initts"
	"lovyanvpn/internal/tunnel"
)

// serve は常駐用の実行。LaunchDaemon (root、ログイン前) から起動する前提で、run と次の点が違う。
//
//   - 設定ディレクトリ (-etc) と状態ディレクトリ (-var) を分けて受け取る。どちらも管理者だけが書ける場所であることを
//     起動のたびに確かめ、そうでなければ始めない (checkManaged)。利用者が書ける場所の設定や状態を root が読み書き
//     すると、利用者が置いた symlink の先を root の権限で読み書きすることになる。
//   - 始める前に、前回の実行の残り (feth と所有記録) を回収する。回収するのは所有者の死亡を確認できたものだけで、
//     所有記録の無いものには手を付けない (-unowned は付けない)。回収しきれなければ始めない。
//   - 記録は標準出力ではなく状態ディレクトリのファイルへ、日付つきで出す (大きくなったら 1 世代だけ残して切り替える)。
//   - 状態を JSON のファイルへ定期的に書く (statusDoc)。
//   - -pub を付けると、状態の抜粋を、一般の利用者が読める場所へも書く (publicStatusDoc)。状態ディレクトリは root の 700
//     なので、利用者のセッションで動くアプリは主の状態 JSON を読めない。
//   - 設定は、設定ディレクトリの active が指すプロファイル (profiles/<名前>.json) を読む (config.LoadActive)。
//     active が無い・指す先が無い・内容が正しくない場合は、理由を記録して終わる。別のプロファイルへは切り替えない。
//     移行前の形 (config.json だけがある) も、その旨を記録して終わる (移行は install.sh が行う)。
//
// 終了シグナル (launchd の停止は SIGTERM) を受けると、run と同じ経路で、この実行が作った feth を片付けて終わる。
//
// 同じ状態ディレクトリへ書くプロセスは 1 つ。これは状態ディレクトリのロック (lockVar) で守る: 記録のファイルを開く前に
// 取り、最後の状態 JSON を書き終えてプロセスが終わるまで持ち続ける。serve と vserve のどちらも同じロックを取るので、
// 手で起動した 2 つ目は、feth の名前が違う設定でも、記録にも状態にも触れずに終わる。
// 以前は「LaunchDaemon は同じラベルのジョブを 1 つしか動かさない」ことと feth の所有の検査に頼っていたが、
// それでは feth の名前が違う実行と vserve を止められず、記録のファイルは feth の検査より前に開いていた。

const (
	statusName = "status.json"
	// pubStatusName は、公開用の状態ファイルの名前 (公開ディレクトリの中。主の状態 JSON とは別のディレクトリ)。
	pubStatusName = "status.json"
	serveLogName  = "lovyanvpn.log"
	lockName      = "serve.lock"
	// serveLogMax を超えたら、記録のファイルを .1 に名前を変えて新しく始める (残すのは 1 世代)。
	serveLogMax = 4 << 20
	// 切り替えに失敗したら、この時間は切り替えを試みずに今のファイルへ書き続ける (1 行ごとに失敗を繰り返さない)。
	serveLogRotateRetry = time.Minute
)

// errVarBusy は、同じ状態ディレクトリを使う実行が既に動いていることを表す。
var errVarBusy = errors.New("同じ状態ディレクトリを使う実行が既に動いている")

// lockVar は状態ディレクトリのロックを取る。返したファイルを閉じる (プロセスが終わる) までロックは続く。
// 待たない: 既に取られていれば errVarBusy。子プロセスには引き継がれない (Go はファイルを close-on-exec で開く)。
func lockVar(dir string) (*os.File, error) {
	path := filepath.Join(dir, lockName)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s が通常ファイルでない", path)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w (%s)", errVarBusy, path)
		}
		return nil, fmt.Errorf("%s をロックできない: %w", path, err)
	}
	return f, nil
}

func cmdServe(args []string, virtual bool) int {
	name := "serve"
	if virtual {
		name = "vserve"
	}
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	etc := fs.String("etc", "", "設定ディレクトリ (設定と鍵。管理者だけが読み書きできる場所)")
	varDir := fs.String("var", "", "状態ディレクトリ (受理時刻・状態 JSON・記録。管理者だけが読み書きできる場所)")
	pubDir := fs.String("pub", "", "公開ディレクトリ (状態の抜粋を、誰でも読める 644 のファイルで置く。管理者だけが書ける場所。省くと書かない)")
	statusEvery := fs.Duration("status-interval", 5*time.Second, "状態 JSON を書く間隔")
	statsEvery := fs.Duration("stats-interval", time.Minute, "記録に stats を出す間隔")
	blocking := rxModeFlag(fs)
	checkOnly := fs.Bool("check", false, "場所の検査と設定の読み込みだけを行い、結果を標準出力に出して終わる (何も作らない・書かない)")
	faultSpec := ""
	if virtual {
		fs.StringVar(&faultSpec, "fault", "", "試験用: データ面の故障を起こす (enxio@時間[,noreopen][,missing])")
	}
	fs.Parse(args)
	var fault *dpFault
	if faultSpec != "" {
		var err error
		if fault, err = parseFault(faultSpec); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	if *etc == "" || *varDir == "" || fs.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "usage: lovyanvpn %s -etc DIR -var DIR [-pub DIR] [-check] [-status-interval D] [-stats-interval D]\n", name)
		return 2
	}
	if *statusEvery < 100*time.Millisecond || *statsEvery < 100*time.Millisecond {
		fmt.Fprintln(os.Stderr, "間隔は 100ms 以上")
		return 2
	}
	// 管理者 = root。vserve (テスト用) は root でなくてよいので、実行している利用者を管理者と見なす。
	owner := uint32(0)
	if virtual {
		owner = uint32(os.Geteuid())
	} else if os.Geteuid() != 0 {
		logf("root で実行する (feth の作成と /dev/bpf に要る)")
		return 2
	}
	for _, d := range []string{*etc, *varDir} {
		if err := checkManaged(d, owner); err != nil {
			logf("始めない: %v", err)
			return 2
		}
	}
	if same, err := sameDir(*etc, *varDir); err != nil || same {
		logf("始めない: 設定ディレクトリと状態ディレクトリは別にする (%s / %s)", *etc, *varDir)
		return 2
	}
	if err := checkEtcFiles(*etc, owner); err != nil {
		logf("始めない: %v", err)
		return 2
	}
	var pubNotes []string
	if *pubDir != "" {
		if err := checkPublicDir(*pubDir, owner); err != nil {
			logf("始めない: %v", err)
			return 2
		}
		for _, d := range []string{*etc, *varDir} {
			if same, err := sameDir(*pubDir, d); err != nil || same {
				logf("始めない: 公開ディレクトリは、設定ディレクトリ・状態ディレクトリと別にする (%s / %s)", *pubDir, d)
				return 2
			}
		}
		pubNotes = publicReach(*pubDir)
	}
	if *checkOnly {
		peers, err := loadServiceConfig(*etc)
		if err != nil {
			logf("check=ng 設定を読めない: %v", err)
			return 2
		}
		l := peers[0]
		pub := ""
		if *pubDir != "" {
			pub = " pub=" + *pubDir
		}
		logf("check=ok role=%s profile=%s etc=%s var=%s%s (場所の所有と権限、プロファイルと鍵の読み込みを確かめた) peers=%d", l.Role, l.Profile, *etc, *varDir, pub, len(peers))
		for _, n := range pubNotes {
			logf("注意: %s", n)
		}
		return 0
	}
	// ここから先は状態ディレクトリへ書く。先にロックを取る (取れなければ、記録のファイルにも触れない)。
	lock, err := lockVar(*varDir)
	if err != nil {
		logf("始めない: %v", err)
		if errors.Is(err, errVarBusy) {
			return 1
		}
		return 2
	}
	defer lock.Close() // 最後の状態 JSON と記録を書き終えてから外れる
	lg, err := openServeLog(filepath.Join(*varDir, serveLogName), serveLogMax)
	if err != nil {
		logf("始めない: 記録のファイルを開けない: %v", err)
		return 2
	}
	defer lg.Close()
	logMu.Lock()
	logOut, logStamp = lg, "2006-01-02 15:04:05.000"
	logMu.Unlock()

	logf("%s 開始 version=%s src=%s pid=%d etc=%s var=%s", name, version, srcHash, os.Getpid(), *etc, *varDir)
	pubPath := ""
	if *pubDir != "" {
		pubPath = filepath.Join(*pubDir, pubStatusName)
		logf("公開用の状態ファイル: %s", pubPath)
		for _, n := range pubNotes {
			logf("注意: %s", n) // 読めないのは読み手の側だけの問題なので、始める (書くこと自体は安全)
		}
	}
	peers, err := loadServiceConfig(*etc)
	if err != nil {
		logf("始めない: 設定を読めない: %v", err)
		return 2
	}
	l := peers[0]
	logf("プロファイル: %s (role=%s)", l.Profile, l.Role)
	if !virtual {
		if rc := reclaimBeforeServe(l.HostIf, l.CarrierIf); rc != 0 {
			return rc
		}
	}
	rc := runTunnel(l, runOpts{
		statePath:   filepath.Join(*varDir, initts.FileName),
		peers:       peers,
		statsEvery:  *statsEvery,
		statusPath:  filepath.Join(*varDir, statusName),
		pubPath:     pubPath,
		statusEvery: *statusEvery,
		virtual:     virtual,
		blocking:    *blocking,
		fault:       fault,
	})
	logf("%s 終了 rc=%d", name, rc)
	return rc
}

// reclaimBeforeServe は前回の実行の残りを回収する。所有記録の無いものは回収しない (Unowned を立てない)。
func reclaimBeforeServe(hostIf, carrierIf string) int {
	if !feth.Exists(hostIf) && !feth.Exists(carrierIf) && !feth.HasRecord(hostIf) && !feth.HasRecord(carrierIf) {
		logf("reclaim: %s %s は無い (何もしない)", hostIf, carrierIf)
		return 0
	}
	r := &feth.Reclaimer{Logf: logf, SelfPID: os.Getpid()}
	if err := r.Reclaim(hostIf, carrierIf); err != nil {
		logf("始めない: 前回の残りを回収しきれない: %v", err)
		return 1
	}
	logf("reclaim ok")
	return 0
}

// ---------------------------------------------------------------- 管理下の場所の検査

// checkManaged は、dir が「管理者 (uid が owner) だけが中身を変えられるディレクトリ」であることを確かめる。
//
//   - dir は絶対パスで、. や .. や重複した / を含まない書き方であること。
//   - / から dir までの全ての要素が、symlink でない実物のディレクトリで、所有者が root か owner、
//     グループ・他人が書けず、権限を与える ACL の項目も無いこと (どれかを書ける利用者は、その下の名前を付け替えて
//     別の場所を指させられる。ACL は mode とは別に書き込みを許せるので、mode だけでは分からない → acl.go)。
//   - dir 自体は、所有者が owner で、グループ・他人には読み書きも一覧もできないこと (700)。
//
// 検査と利用の間に差し替えられる余地は、検査が通った場合には無い (差し替えられるのは root と owner だけ)。
func checkManaged(dir string, owner uint32) error {
	if err := checkChain(dir, owner, true); err != nil {
		return err
	}
	return checkOwnedDir(dir, owner, true)
}

// checkPublicDir は、dir が「管理者 (uid が owner) だけが中身を変えられ、ほかの利用者も読んでよいディレクトリ」で
// あることを確かめる (公開用の状態ファイルの置き場所)。checkManaged との違いは、dir 自体に 700 を求めないことだけ:
// 途中の要素と dir が symlink でなく、所有者が管理者で、グループ・他人が書けず、権限を与える ACL の項目も無いこと。
// root がここへ書くので、書ける利用者が居てはならない点は、設定・状態のディレクトリと同じ。
func checkPublicDir(dir string, owner uint32) error {
	if err := checkChain(dir, owner, true); err != nil {
		return err
	}
	return checkOwnedDir(dir, owner, false)
}

// publicReach は、/ から dir までの要素のうち、他人 (所有者でもグループでもない利用者) が通れないもの・dir 自体を
// 一覧できないことを、注意の文として返す (無ければ空)。安全の条件ではなく、公開用の状態ファイルが読み手に届くかどうか
// の確認なので、これで始めるのをやめることはしない (トンネルの動作に関わらない)。
func publicReach(dir string) []string {
	var notes []string
	for cur := dir; ; cur = filepath.Dir(cur) {
		if st, err := os.Stat(cur); err == nil && st.Mode().Perm()&0o001 == 0 {
			notes = append(notes, fmt.Sprintf("%s の権限 %04o は、他の利用者が通れない (公開用の状態ファイルを読めない)", cur, st.Mode().Perm()))
		}
		if cur == "/" || cur == filepath.Dir(cur) {
			break
		}
	}
	return notes
}

// cleanAbs は、path が絶対パスで、. や .. や重複した / を含まない書き方であることを確かめる。
func cleanAbs(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("%s: 絶対パスを、. や .. を含まない形で指定する", path)
	}
	return nil
}

// checkChain は、/ から path までの要素を上から順に調べる: symlink でない実物のディレクトリで、所有者が root か owner、
// グループ・他人が書けず、権限を与える ACL の項目が無いこと。
// mustExist が偽なら、まだ無い要素に当たった所で終える (そこから下は、これから管理者が作る。導入の前の検査用)。
func checkChain(path string, owner uint32, mustExist bool) error {
	if err := cleanAbs(path); err != nil {
		return err
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if path == "/" {
		parts = nil
	}
	cur := "/"
	for i := -1; i < len(parts); i++ {
		if i >= 0 {
			cur = filepath.Join(cur, parts[i])
		}
		st, err := os.Lstat(cur)
		if err != nil {
			if !mustExist && os.IsNotExist(err) {
				return nil
			}
			return fmt.Errorf("%s を調べられない: %w", cur, err)
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s が symlink (%s までの途中に symlink を置かない)", cur, path)
		}
		if !st.IsDir() {
			return fmt.Errorf("%s がディレクトリでない", cur)
		}
		uid := st.Sys().(*syscall.Stat_t).Uid
		if uid != 0 && uid != owner {
			return fmt.Errorf("%s の所有者 (uid %d) が管理者でない", cur, uid)
		}
		if st.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("%s の権限 %04o は、グループか他人が書ける", cur, st.Mode().Perm())
		}
		if err := checkACL(cur); err != nil {
			return err
		}
	}
	return nil
}

// checkOwnedDir は、dir 自体が「所有者が owner の実物のディレクトリ」であることを確かめる (途中の要素は checkChain)。
// private なら、グループ・他人に権限が無いこと (700) も求める。そうでなければ、書けないことだけを求める。
func checkOwnedDir(dir string, owner uint32, private bool) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("%s を調べられない: %w", dir, err)
	}
	if !st.IsDir() { // symlink もここで止まる (Lstat)
		return fmt.Errorf("%s が実物のディレクトリでない (%s)", dir, st.Mode().Type())
	}
	if uid := st.Sys().(*syscall.Stat_t).Uid; uid != owner {
		return fmt.Errorf("%s の所有者 (uid %d) が管理者 (uid %d) でない", dir, uid, owner)
	}
	switch {
	case private && st.Mode().Perm()&0o077 != 0:
		return fmt.Errorf("%s の権限 %04o が広すぎる (700 にする)", dir, st.Mode().Perm())
	case st.Mode().Perm()&0o022 != 0:
		return fmt.Errorf("%s の権限 %04o は、グループか他人が書ける", dir, st.Mode().Perm())
	}
	return checkACL(dir)
}

// checkOwnedFile は、path が「所有者が owner の通常ファイルで、権限を与える ACL の項目が無い」ことを確かめる。
// private なら権限が 600 か 400 であること (グループ・他人に権限が無く、実行もできない) を、そうでなければ
// グループ・他人が書けないことを求める。
func checkOwnedFile(path string, owner uint32, private bool) error {
	st, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%s を調べられない: %w", path, err)
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s が通常ファイルでない (%s)", path, st.Mode().Type())
	}
	if uid := st.Sys().(*syscall.Stat_t).Uid; uid != owner {
		return fmt.Errorf("%s の所有者 (uid %d) が管理者 (uid %d) でない", path, uid, owner)
	}
	switch {
	case private && st.Mode().Perm()&0o177 != 0:
		return fmt.Errorf("%s の権限 %04o が広すぎる (600 にする)", path, st.Mode().Perm())
	case st.Mode().Perm()&0o022 != 0:
		return fmt.Errorf("%s の権限 %04o は、グループか他人が書ける", path, st.Mode().Perm())
	}
	return checkACL(path)
}

// checkManagedFiles は、設定ディレクトリの中身がすべて「所有者が owner、権限が 600 (グループ・他人に権限が無く、
// 実行もできない)、権限を与える ACL の項目が無い通常ファイル」であることを確かめる
// (symlink・ディレクトリ・他人のファイル・ACL で読めるファイルが混ざっていたら始めない)。
func checkManagedFiles(dir string, owner uint32) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("%s を調べられない: %w", dir, err)
	}
	for _, e := range ents {
		if err := checkOwnedFile(filepath.Join(dir, e.Name()), owner, true); err != nil {
			return err
		}
	}
	return nil
}

// checkEtcFiles は、常駐用の設定ディレクトリの中身を確かめる: checkManagedFiles と同じく、すべて「所有者が owner の
// 600 の通常ファイル」であること。例外は profiles という名前の 1 つだけで、これは「所有者が owner の 700 の実物の
// ディレクトリ (symlink でない・ACL なし)」で、その中身がすべて 600 の通常ファイルであること (プロファイルは事前共有鍵の
// 値を含むので、鍵のファイルと同じ基準)。profiles の下に、さらにディレクトリを置くことはできない。
func checkEtcFiles(dir string, owner uint32) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("%s を調べられない: %w", dir, err)
	}
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		if e.Name() == config.ProfilesDir {
			if err := checkOwnedDir(p, owner, true); err != nil {
				return err
			}
			if err := checkManagedFiles(p, owner); err != nil {
				return err
			}
			continue
		}
		if err := checkOwnedFile(p, owner, true); err != nil {
			return err
		}
	}
	return nil
}

func sameDir(a, b string) (bool, error) {
	sa, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	sb, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	return os.SameFile(sa, sb), nil
}

// ---------------------------------------------------------------- 記録のファイル

// serveLog は記録を 1 つのファイルへ追記し、max を超えたら .1 に名前を変えて新しいファイルで続ける。
// launchd の標準出力へ出し続けると、切り替える手段が無くファイルが際限なく大きくなる。
//
// 切り替え (名前の変更) に失敗しても記録は止めない: 今のファイルへ書き続け (上限を超える)、serveLogRotateRetry ごとに
// 切り替えをやり直す。失敗の回数は状態 JSON の log に出す (logDoc)。
type serveLog struct {
	mu         sync.Mutex
	path       string
	max        int64
	f          *os.File
	size       int64
	retryAt    time.Time // これより前は切り替えを試みない (直前の切り替えが失敗した)
	rotateErrs uint64
	lastErr    string
	lastErrAt  time.Time
}

func openServeLog(path string, max int64) (*serveLog, error) {
	l := &serveLog{path: path, max: max}
	if err := l.open(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *serveLog) open() error {
	// O_NOFOLLOW: この名前が symlink なら開かない。開いたものが通常ファイルであることも確かめる。
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = fmt.Errorf("%s が通常ファイルでない", l.path)
	}
	if err != nil {
		f.Close()
		return err
	}
	l.f, l.size = f, st.Size()
	return nil
}

func (l *serveLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		if err := l.open(); err != nil {
			return 0, err
		}
	}
	if now := time.Now(); l.size > 0 && l.size+int64(len(p)) > l.max && !now.Before(l.retryAt) {
		l.f.Close()
		l.f = nil
		if err := os.Rename(l.path, l.path+".1"); err != nil {
			l.rotateErrs++
			l.lastErr, l.lastErrAt, l.retryAt = "切り替え: "+err.Error(), now, now.Add(serveLogRotateRetry)
		}
		// 切り替えられた場合は新しいファイルを、失敗した場合は今までのファイルを開いて続きに書く
		if err := l.open(); err != nil {
			return 0, err
		}
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

// rotateStats は、切り替えに失敗した回数と、最後の失敗を返す。
func (l *serveLog) rotateStats() (errs uint64, last string, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rotateErrs, l.lastErr, l.lastErrAt
}

func (l *serveLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}

// ---------------------------------------------------------------- 受理時刻の保存の成否

// initTSTracker は、受理時刻のファイルの読み込みの結果と、保存の成否を覚える (状態 JSON に出す)。
// Engine が保存の失敗を記録に出すのは最初の数回だけなので、失敗が続いているかどうかはここの数で見る。
type initTSTracker struct {
	mu         sync.Mutex
	path       string // 空なら対象外 (initiator)
	loadState  string // 起動時の状態
	state      string // 今の状態 (保存に成功したら ok)
	floor      uint64 // 起動時に読んだ値と、保存に成功した値の大きい方
	lastSave   string // "none" (まだ保存していない) / "ok" / "error"
	lastSaveAt time.Time
	lastErr    string
	saveOK     uint64
	saveErrs   uint64
}

func (t *initTSTracker) start(path, state string, floor uint64) {
	t.mu.Lock()
	t.path, t.loadState, t.state, t.floor, t.lastSave = path, state, state, floor, "none"
	t.mu.Unlock()
}

// save は Engine の SaveInitTS。
func (t *initTSTracker) save(ts uint64) error {
	err := initts.Save(t.path, ts)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lastSaveAt = time.Now()
	if err != nil {
		t.lastSave, t.lastErr = "error", err.Error()
		t.saveErrs++
		return err
	}
	t.lastSave, t.lastErr, t.state = "ok", "", initTSOK
	t.saveOK++
	if ts > t.floor {
		t.floor = ts
	}
	return nil
}

// initTSDoc は状態 JSON の init_ts。
type initTSDoc struct {
	Applicable bool `json:"applicable"` // false = initiator (受理時刻を持たない)。以下の項目は出さない
	// State は受理時刻のファイルの今の状態: none (無い) / ok / corrupt (在るが使えない) / unreadable (在るが読めない)。
	// corrupt と unreadable は、再起動のあとに過去の開始の再送を入口で落とせない状態 (劣化)。
	State     string `json:"state,omitempty"`
	LoadState string `json:"load_state,omitempty"` // 起動時の状態 (同じ 4 種類)
	// FloorNS は、これ以下の時刻の開始を受け付けない値 (相手の時計の UnixNano)。JSON の数値は 2^53 を超えると
	// 読み手によって丸められるので、10 進の文字列で出す。"0" は値なし。
	FloorNS        string `json:"floor_ns,omitempty"`
	FloorTime      string `json:"floor_time,omitempty"`      // FloorNS を時刻として読んだもの (値なしなら空)
	LastSave       string `json:"last_save,omitempty"`       // none (起動してからまだ保存していない) / ok / error
	LastSaveAt     string `json:"last_save_at,omitempty"`    // 最後に保存を試みた時刻
	LastSaveError  string `json:"last_save_error,omitempty"` // 最後の保存が失敗なら、その理由
	SaveOKCount    uint64 `json:"save_ok_count"`             // 起動してから保存に成功した回数
	SaveErrorCount uint64 `json:"save_error_count"`          // 起動してから保存に失敗した回数
	Path           string `json:"path,omitempty"`            // ファイルの場所
}

func (t *initTSTracker) doc() initTSDoc {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.path == "" {
		return initTSDoc{}
	}
	d := initTSDoc{
		Applicable: true, State: t.state, LoadState: t.loadState, FloorNS: fmt.Sprint(t.floor),
		LastSave: t.lastSave, LastSaveError: t.lastErr, SaveOKCount: t.saveOK, SaveErrorCount: t.saveErrs, Path: t.path,
	}
	if t.floor != 0 {
		d.FloorTime = time.Unix(0, int64(t.floor)).Format(time.RFC3339)
	}
	if !t.lastSaveAt.IsZero() {
		d.LastSaveAt = t.lastSaveAt.Format(time.RFC3339)
	}
	return d
}

// ---------------------------------------------------------------- 状態 JSON

// statusSchema は statusDoc の版。項目の意味を変えたら上げる (項目を足すだけなら上げない)。
// 2: state に cleanup_failed を足した。版 1 の読み手は running 以外をすべて「片付けて終了した」と読むので、
// 片付けの失敗を成功と読み違えないように版を上げた (版 1 のツールは、版 2 の状態を「読めない」と答える)。
const statusSchema = 2

// 状態 JSON の state。
const (
	stateRunning       = "running"
	stateStopped       = "stopped"        // 片付けまで終えて終了した
	stateCleanupFailed = "cleanup_failed" // 終了したが、片付けに失敗した (feth が残っている可能性。理由は cleanup_error)
)

// logDoc は状態 JSON の log: 記録 (lovyanvpn.log) を書けなかった回数。0 でなければ、記録に抜けがある。
type logDoc struct {
	WriteErrorCount  uint64 `json:"write_error_count"`       // 起動してから、記録の行を書けなかった回数
	RotateErrorCount uint64 `json:"rotate_error_count"`      // 起動してから、記録のファイルの切り替えに失敗した回数
	LastError        string `json:"last_error,omitempty"`    // 最後の失敗の理由 (書き込みか切り替えかを先頭に付ける)
	LastErrorAt      string `json:"last_error_at,omitempty"` // その時刻
}

// currentLogDoc は、今の記録の出し先の失敗の数を返す。
func currentLogDoc() logDoc {
	logMu.Lock()
	defer logMu.Unlock()
	d := logDoc{WriteErrorCount: logWriteErrs, LastError: logLastErr}
	at := logLastErrAt
	if lg, ok := logOut.(*serveLog); ok {
		errs, last, rat := lg.rotateStats()
		d.RotateErrorCount = errs
		if rat.After(at) {
			d.LastError, at = last, rat
		}
	}
	if !at.IsZero() {
		d.LastErrorAt = at.Format(time.RFC3339)
	}
	return d
}

// statusDoc は serve が状態ディレクトリの status.json に書く内容。lovyanvpnctl (status サブコマンド) と、のちの GUI が読む。
// 鍵・設定の値は入れない。
type statusDoc struct {
	Peers   []peerStatus `json:"peers,omitempty"`
	Schema  int          `json:"schema"`
	Version string       `json:"version"`
	Src     string       `json:"src"`
	PID     int          `json:"pid"`
	Role    string       `json:"role"`
	// Profile は、この実行が起動時に読んだ (使っている) プロファイルの名前。Profiles は、書いた時点で設定ディレクトリに
	// 在るプロファイルの名前の一覧 (書くたびに調べ直す。調べられなければ、前に調べた一覧)。
	Profile  string   `json:"profile,omitempty"`
	Profiles []string `json:"profiles,omitempty"`
	State    string   `json:"state"` // running / stopped / cleanup_failed (stateRunning ほか)
	// CleanupError は、state が cleanup_failed のときの、片付けの失敗の理由。
	CleanupError string  `json:"cleanup_error,omitempty"`
	StartedAt    string  `json:"started_at"`   // トンネルを立ち上げた時刻
	UpdatedAt    string  `json:"updated_at"`   // この内容を書いた時刻。running なのにこれが古ければ、プロセスが止まっている
	IntervalSec  float64 `json:"interval_sec"` // 書く間隔
	UptimeSec    int64   `json:"uptime_sec"`

	Established bool   `json:"established"` // 使える鍵世代がある
	Peer        string `json:"peer"`        // 相手の最新アドレス (まだ無ければ空)
	// SessionAgeSec は今の鍵世代ができてからの秒数 (鍵世代が無ければ null)。スリープ中は進まない。
	SessionAgeSec *int64 `json:"session_age_sec"`
	HandshakesOK  uint64 `json:"handshakes_ok"` // 成立したハンドシェイクの数 (鍵世代の通し番号)
	WakeCount     uint64 `json:"wake_count"`    // スリープからの復帰を検出した回数

	HostIf       string `json:"host_if"`
	CarrierIf    string `json:"carrier_if"`
	Overlay      string `json:"overlay"`                 // トンネル内の自機のアドレス
	MTU          int    `json:"mtu,omitempty"`           // 起動時に読んだ設定 MTU
	EffectiveMTU int    `json:"effective_mtu,omitempty"` // 現在適用中の実効 MTU

	// DataPlane は搬送側 (feth + BPF) の読み書きの健全性。established とは別に見る: established が true でも、
	// ここの state が ok でなければフレームを運べていない (古い版が書いた状態 JSON には無い項目)。
	DataPlane *dataPlaneDoc `json:"dataplane,omitempty"`

	InitTS initTSDoc `json:"init_ts"`
	Log    logDoc    `json:"log"`
	Stats  string    `json:"stats"` // 記録の stats 行と同じ数え上げ (調査用)
}

// publicStatusSchema は publicStatusDoc の版。項目の意味を変えたら上げる (項目を足すだけなら上げない)。
// 主の状態 JSON の版 (statusSchema) とは別に数える。
// endpoints・listen を足したときも上げていない: 読み手 (アプリ) は知らない項目を読み飛ばし、知らない版は「読めない」と
// して扱う。上げると、既に動いている読み手が、意味の変わっていない既存の項目まで読めなくなる。
const publicStatusSchema = 1

// publicStatusDoc は、公開用の状態ファイルの内容。誰でも読める場所に 644 で置くので、**ここに在る項目だけ**を出す
// (許可リスト)。主の状態 JSON (statusDoc) に項目を足しても、ここへ足さない限り公開されない。
// 入れないもの: 受理時刻 (floor ほか)、記録の失敗の詳細、インターフェース名とトンネル内のアドレス、失敗の理由の文
// (cleanup_error・dataplane.last_error ほか。OS のエラー文やパスを含む)、stats 行 (peers 内を含む)。鍵は主の側にも無い。
// 設定の値は、下の Endpoints・Listen と、プロファイルの名前 (Profile・Profiles) だけを出す (アプリが、今の設定値と
// 切り替えの選択肢を、管理者の確認なしで表示するため。どれも秘密ではない: 相手の宛先は通信すれば経路上で見え、
// 待ち受けのポートは外から調べられる。プロファイルの名前は利用者が付ける呼び名で、鍵・事前共有鍵とは無関係)。
// Endpoints・Listen は主の状態 JSON には無いので、publicStatus が設定から直接入れる。
type publicStatusDoc struct {
	Peers   []publicPeerStatus `json:"peers,omitempty"`
	Schema  int                `json:"schema"` // publicStatusSchema
	Version string             `json:"version"`
	Src     string             `json:"src"`
	PID     int                `json:"pid"`
	Role    string             `json:"role"`
	State   string             `json:"state"` // running / stopped / cleanup_failed (理由は出さない)
	// UpdatedAt はこの内容を書いた時刻。読み手に分かるのは、この時点の状態だけ: 新しい running は「この時点では動いて
	// いた」で、そのあとの停止を否定しない。IntervalSec の 3 回分 + 5 秒より古い・今より先の時刻・ファイルが無い、は
	// どれも「公開状態を確認できない (状態不明)」で、「止まっている」ではない (公開側だけ書けなくてもトンネルは続けるので、
	// 動いたまま古くなる・無いままになることがある)。読み手は、これだけで停止と断定せず、操作を自動で実行しない。
	UpdatedAt   string  `json:"updated_at"`
	IntervalSec float64 `json:"interval_sec"` // 書く間隔 (古さの判断の基準)

	Established   bool   `json:"established"`
	Peer          string `json:"peer"`
	SessionAgeSec *int64 `json:"session_age_sec"`
	HandshakesOK  uint64 `json:"handshakes_ok"`
	WakeCount     uint64 `json:"wake_count"`

	DataPlane *publicDataPlaneDoc `json:"dataplane,omitempty"`

	// Endpoints は、initiator だけ: 設定の接続先の一覧 (設定に書いてある文字列のまま。解決した結果ではない)。
	// Listen は、responder だけ: 設定の待ち受け (文字列のまま)。どちらも、この実行が起動時に読んだ値で、そのあとの
	// 設定ファイルの書き換え (lovyanvpnctl set-endpoints / set-listen) は、起動し直すまでここに現れない。
	Endpoints    []string `json:"endpoints,omitempty"`
	Listen       string   `json:"listen,omitempty"`
	MTU          int      `json:"mtu,omitempty"`           // 起動時に読んだ設定 MTU
	EffectiveMTU int      `json:"effective_mtu,omitempty"` // 現在適用中の実効 MTU

	// Profile は、この実行が起動時に読んだ (使っている) プロファイルの名前。Endpoints・Listen は、このプロファイルの値。
	// 有効なプロファイルの切り替え・名前の変更は、起動し直すまでここに現れない。
	// Profiles は、書いた時点で在るプロファイルの名前の一覧 (名前の順)。追加・削除・名前の変更は、次に書くときに現れる
	// (起動し直さなくてよい)。そのため、有効なプロファイルの名前を変えた直後は、Profile が Profiles に無い名前に
	// なることがある (起動し直すと揃う)。
	Profile  string   `json:"profile,omitempty"`
	Profiles []string `json:"profiles,omitempty"`
}

// publicPeerStatus は公開してよいピア状態の項目だけを持つ。
type publicPeerStatus struct {
	Name          string `json:"name"`
	Established   bool   `json:"established"`
	Endpoint      string `json:"peer"`
	Age           *int64 `json:"session_age_sec"`
	HandshakesOK  uint64 `json:"handshakes_ok"`
	WakeCount     uint64 `json:"wake_count"`
	DroppedSource uint64 `json:"drop_overlay_source"`
}

// publicDataPlaneDoc は、データ面の要約 (状態と回数だけ。デバイス名・ifindex・失敗の理由の文は出さない)。
type publicDataPlaneDoc struct {
	State             string `json:"state"`
	WriteState        string `json:"write_state"`
	ReadErrorCount    uint64 `json:"read_error_count"`
	WriteErrorCount   uint64 `json:"write_error_count"`
	ReattachCount     uint64 `json:"reattach_count"`
	ReattachFailCount uint64 `json:"reattach_fail_count"`
}

// publicStatus は、主の状態から公開用の抜粋を作る。主と同じ 1 つの内容から作るので、2 つのファイルの値は食い違わない。
// f は起動時に読んだ設定 (nil なら設定の項目を出さない)。出すのは、役割に合う 1 項目だけ。
func publicStatus(d *statusDoc, f *config.File) publicStatusDoc {
	p := publicStatusDoc{
		Schema: publicStatusSchema, Version: d.Version, Src: d.Src, PID: d.PID, Role: d.Role, State: d.State,
		UpdatedAt: d.UpdatedAt, IntervalSec: d.IntervalSec,
		Established: d.Established, Peer: d.Peer, HandshakesOK: d.HandshakesOK, WakeCount: d.WakeCount,
		MTU: d.MTU, EffectiveMTU: d.EffectiveMTU,
		Profile: d.Profile,
	}
	for _, peer := range d.Peers {
		p.Peers = append(p.Peers, publicPeerStatus{
			Name: peer.Name, Established: peer.Established, Endpoint: peer.Endpoint, Age: peer.Age,
			HandshakesOK: peer.HandshakesOK, WakeCount: peer.WakeCount, DroppedSource: peer.DroppedSource,
		})
	}
	if len(d.Profiles) > 0 {
		p.Profiles = append([]string{}, d.Profiles...)
	}
	if d.SessionAgeSec != nil {
		sec := *d.SessionAgeSec
		p.SessionAgeSec = &sec
	}
	if dp := d.DataPlane; dp != nil {
		p.DataPlane = &publicDataPlaneDoc{
			State: dp.State, WriteState: dp.WriteState, ReadErrorCount: dp.ReadErrorCount, WriteErrorCount: dp.WriteErrorCount,
			ReattachCount: dp.ReattachCount, ReattachFailCount: dp.ReattachFailCount,
		}
	}
	if f != nil {
		switch f.Role {
		case config.RoleInitiator:
			p.Endpoints = append([]string{}, f.Endpoints...)
		case config.RoleResponder:
			p.Listen = f.Listen
		}
	}
	return p
}

// dataPlaneDown は、状態 JSON が「データ面が健全でない」と言っているかどうか (項目が無い古い内容は、健全として読む)。
// 書き込みの側の劣化 (write_state=error) は state にも error として出るが、ここでも直接見る。
func (d *statusDoc) dataPlaneDown() bool {
	return d.DataPlane != nil && (d.DataPlane.State != dpOK || d.DataPlane.WriteState == dpError)
}

// statusWriter は状態 JSON を書く。書くのは、start が起こす定期の書き込み (running) と、finish の最後の 1 回。
// finish は定期の書き込みが終わったことを待ってから書くので、最後の内容が、遅れて終わった定期の書き込みで
// 上書きされることは無い (1 回の書き込みは一時ファイル + rename で、それ自体は順序を守らない)。
// pubPath が空でなければ、同じ内容の抜粋 (publicStatusDoc) を、主の状態 JSON を書くたびに続けて書く。定期の書き込みも
// 最後の 1 回も同じ write を通るので、終了時の扱い (stopped / cleanup_failed) と書き込みの順序の保証は主と同じ。
type statusWriter struct {
	peers   []runningPeer
	path    string
	pubPath string // 公開用の状態ファイル (空なら書かない)
	pubErrs int
	every   time.Duration
	l       *config.Loaded
	e       *tunnel.Engine
	tr      *initTSTracker
	dp      *dataPlane
	started time.Time
	errs    int
	// profiles は、最後に調べられたプロファイルの名前の一覧 (write を呼ぶのは 1 度に 1 つなので、排他は要らない)
	profiles []string
	stopc    chan struct{} // 閉じると定期の書き込みが終わる
	done     chan struct{} // 定期の書き込みが終わると閉じる
}

func newStatusWriter(path string, every time.Duration, l *config.Loaded, e *tunnel.Engine, tr *initTSTracker, dp *dataPlane) *statusWriter {
	return &statusWriter{path: path, every: every, l: l, e: e, tr: tr, dp: dp, started: time.Now()}
}

func (w *statusWriter) doc(state, cleanupErr string) statusDoc {
	now := time.Now()
	d := statusDoc{
		Schema: statusSchema, Version: version, Src: srcHash, PID: os.Getpid(), Role: w.l.Role, State: state, CleanupError: cleanupErr,
		StartedAt: w.started.Format(time.RFC3339), UpdatedAt: now.Format(time.RFC3339Nano), IntervalSec: w.every.Seconds(),
		UptimeSec:   int64(now.Sub(w.started).Seconds()),
		Established: state == stateRunning && w.e.Established(), HandshakesOK: w.e.St.HsOK.Load(), WakeCount: w.e.St.Wake.Load(),
		HostIf: w.l.HostIf, CarrierIf: w.l.CarrierIf, Overlay: w.l.HostCIDR,
		MTU: w.l.MTU, EffectiveMTU: w.e.EffectiveMTU(),
		InitTS: w.tr.doc(), Log: currentLogDoc(), Stats: w.e.St.Line(),
	}
	if w.l.Profile != "" { // 常駐用の設定 (プロファイル方式) で動いている
		if names, err := config.ProfileNames(w.l.Dir); err == nil {
			w.profiles = names
		}
		d.Profile, d.Profiles = w.l.Profile, w.profiles
	}
	if w.dp != nil {
		d.DataPlane = w.dp.doc()
	}
	if p := w.e.Peer(); p.IsValid() {
		d.Peer = p.String()
	}
	if age, ok := w.e.SessionAge(); ok {
		sec := int64(age / time.Second)
		d.SessionAgeSec = &sec
	}
	if len(w.peers) > 0 {
		var representative *runningPeer
		for i := range w.peers {
			p := &w.peers[i]
			row := p.status(state)
			if representative == nil || row.Established && !d.Established {
				representative = p
				d.Profile, d.Established, d.Peer = row.Name, row.Established, row.Endpoint
				d.SessionAgeSec, d.HandshakesOK, d.WakeCount = row.Age, row.HandshakesOK, row.WakeCount
				d.Stats, d.InitTS = row.Stats, p.tracker.doc()
			}
			d.Peers = append(d.Peers, row)
		}
	}
	return d
}

func (w *statusWriter) write(state, cleanupErr string) {
	d := w.doc(state, cleanupErr)
	// 書けなくてもトンネルは止めない。記録に出すのは最初の数回だけ (間隔ごとに同じ行で埋めない)。
	if err := writeStatus(w.path, d); err != nil {
		if w.errs++; w.errs <= 3 {
			logf("状態 JSON を書けない (%d 回目): %v", w.errs, err)
		}
	}
	if w.pubPath == "" {
		return
	}
	// 主の側が書けなくても、公開用は書く (別のディレクトリなので、片方だけ書けないことがある)
	if err := writePublicStatus(w.pubPath, publicStatus(&d, &w.l.File)); err != nil {
		if w.pubErrs++; w.pubErrs <= 3 {
			logf("公開用の状態ファイルを書けない (%d 回目): %v", w.pubErrs, err)
		}
	}
}

// start は定期の書き込みを始める (すぐに 1 回、以後は every ごと)。終わらせるのは finish。
func (w *statusWriter) start() {
	w.stopc, w.done = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(w.done)
		w.write(stateRunning, "")
		t := time.NewTicker(w.every)
		defer t.Stop()
		for {
			select {
			case <-w.stopc:
				return
			case <-t.C:
				w.write(stateRunning, "")
			}
		}
	}()
}

// finish は、定期の書き込みを止め、止まったことを待ってから、最後の内容を書く。
// cleanupErr は片付け (feth の破棄) の結果: nil なら stopped、失敗なら cleanup_failed と理由を書く。
func (w *statusWriter) finish(cleanupErr error) {
	if w.stopc != nil {
		close(w.stopc)
		<-w.done
		w.stopc = nil
	}
	if cleanupErr != nil {
		w.write(stateCleanupFailed, cleanupErr.Error())
		return
	}
	w.write(stateStopped, "")
}

// statusBeforeRename は試験用: 状態 JSON の一時ファイルを書き終えて、rename する直前に呼ぶ (書き込みの順序を固定する)。
var statusBeforeRename func(d *statusDoc)

// writeStatus は同じディレクトリの新しい一時ファイルへ書いてから rename で置き換える (読み手に書きかけを見せない)。
// 電源断のあとに残る必要は無い (起動のたびに書き直す) ので、fsync はしない。
func writeStatus(path string, d statusDoc) error {
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(path, append(b, '\n'), 0o600, false, func() {
		if statusBeforeRename != nil {
			statusBeforeRename(&d)
		}
	})
}

// pubStatusMode は、公開用の状態ファイルの権限 (誰でも読める・書けるのは所有者だけ)。
const pubStatusMode = 0o644

// pubStatusMaxBytes は、公開用の状態ファイルに書く内容の上限 (64 KiB)。読み手 (アプリ) は 1 MiB を超えるファイルを
// 読まないので、それより十分小さい値で、書き手の側で止める。大きさが変わる項目は endpoints だけで、set-endpoints が
// 受ける最大の一覧 (maxEndpoints 件 × maxEndpointLen 文字) でも全体は 6 KiB に届かない (TestPublicStatusSizeBound)。
// プロファイルの名前の一覧 (profiles) も、add-profile が受ける最大 (config.MaxProfiles 件 × 32 文字) で 1.5 KiB に届かない。
// ここで止まるのは、プロファイルを手で編集して接続先を大量に書いた場合など、設定コマンドを通らない設定だけ。
// 超えた内容を切り詰めては書かない: 一覧の一部だけ・項目なしの内容は、読み手には「設定がそうなっている」と見える。
// 書かなければ前の内容が古くなり、読み手は鮮度の決まり (UpdatedAt) で「状態不明」として扱う。
const pubStatusMaxBytes = 64 << 10

// writePublicStatus は公開用の状態ファイルを書く。主の状態 JSON と同じく、新しい一時ファイルを書いてから rename で
// 置き換える (読み手に書きかけを見せない)。一時ファイルは 600 で作られ、書き終えて 644 にしてから名前を付ける。
//
// 内容が pubStatusMaxBytes を超える場合は書かずにエラーを返す (前の内容が残る。呼び出し側が記録に出す)。
func writePublicStatus(path string, d publicStatusDoc) error {
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if len(b) > pubStatusMaxBytes {
		return fmt.Errorf("内容が大きすぎる (%d バイト。上限 %d バイト)。書かない (設定の endpoints・プロファイルの数が多すぎないか確かめる)", len(b), pubStatusMaxBytes)
	}
	return replaceFile(path, b, pubStatusMode, false, nil)
}

// replaceFile は、同じディレクトリに新しい一時ファイル (600。O_EXCL で作るので、既にある名前や symlink を開かない) を
// 書き、権限を mode にしてから、rename で path を置き換える。beforeRename は、書き終えて rename する直前に呼ぶ。
// sync なら、rename の前に中身を、rename のあとにディレクトリを fsync する (電源断のあとに残る必要があるもの = 設定用。
// 状態 JSON は起動のたびに書き直すので要らない)。
//
// エラーを返した場合、path は置き換わっていない (一時ファイルは消してある)。nil を返した場合は置き換わっている
// (ディレクトリの fsync の失敗は返さない: 置き換え自体は済んでいて、「変えていない」と読まれるエラーにしない)。
func replaceFile(path string, b []byte, mode os.FileMode, sync bool, beforeRename func()) error {
	tmp, err := stageFile(path, b, mode, sync)
	if err != nil {
		return err
	}
	if beforeRename != nil {
		beforeRename()
	}
	if err := commitFile(tmp, path, sync); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// stageFile は replaceFile の前半: path と同じディレクトリに、中身を書き終えた一時ファイルを作り、その名前を返す。
// path には触れない。エラーを返した場合、一時ファイルは残っていない。
func stageFile(path string, b []byte, mode os.FileMode, sync bool) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return "", err
	}
	_, err = f.Write(b)
	if err == nil && mode != 0o600 {
		err = f.Chmod(mode) // umask に左右されないよう、明示して付ける
	}
	if err == nil && sync {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// commitFile は replaceFile の後半: stageFile が作った一時ファイル tmp を、rename で path に置く。
// エラーを返した場合、path は置き換わっておらず、tmp は残っている (消すか、残して場所を伝えるかは呼び出し側が決める)。
func commitFile(tmp, path string, sync bool) error {
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if sync {
		if d, derr := os.Open(filepath.Dir(path)); derr == nil {
			d.Sync() // 失敗しても、置き換え自体は済んでいる
			d.Close()
		}
	}
	return nil
}

// readStatus は状態 JSON を読む。symlink・通常ファイル以外は読まない。
func readStatus(path string) (*statusDoc, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil {
		return nil, err
	} else if !st.Mode().IsRegular() {
		return nil, errors.New("通常ファイルでない")
	}
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return nil, err
	}
	var d statusDoc
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("形式が正しくない: %v", err)
	}
	if d.Schema != statusSchema {
		return nil, fmt.Errorf("版 %d は読めない (このツールが読めるのは %d)", d.Schema, statusSchema)
	}
	return &d, nil
}

// statusStale は、running と書かれているのに更新が止まっているかどうか (プロセスが片付けなしで終わった等)。
// 余裕は、書く間隔の 3 回分 + 5 秒。更新の時刻が今より 5 秒を超えて先にある場合 (時計が戻された) も、新しいとは
// 読まない: 動いている serve は次の間隔で今の時刻に書き直すので、先の時刻のまま残っているなら書き手はいない。
func statusStale(d *statusDoc, now time.Time) (bool, time.Duration) {
	at, err := time.Parse(time.RFC3339Nano, d.UpdatedAt)
	if err != nil {
		return true, 0
	}
	age := now.Sub(at)
	return age > time.Duration(3*d.IntervalSec*float64(time.Second))+5*time.Second || age < -5*time.Second, age
}

// 終了コード (status)。
const (
	rcStatusConnected = 0 // 動いていて接続中 (鍵があり、データ面も健全)
	rcStatusNoSession = 1 // 動いているが通信できない (未接続、または鍵はあるがデータ面が止まっている)
	rcStatusDown      = 3 // 動いていない (停止済み・片付けに失敗して終了・更新が止まっている)
	rcStatusUnknown   = 4 // 分からない (状態 JSON が無い・読めない・サービスの実際の状態と食い違う)
)

// statusCode は、状態 JSON だけから終了コードを決める。
func statusCode(d *statusDoc, now time.Time) int {
	stale, _ := statusStale(d, now)
	switch {
	case d.State != stateRunning || stale:
		return rcStatusDown
	case !d.Established || d.dataPlaneDown():
		return rcStatusNoSession
	}
	return rcStatusConnected
}

// reconcileService は、状態 JSON からの判定 code を、launchd 上のサービスの実際の状態 svc と突き合わせる。
// 状態 JSON は「最後に書いた内容」でしかない: 新しい running の内容が残っていても、書いたプロセスがもう居ない
// (止めた直後・手で起動した別の実行が書いた) ことがある。0 と 1 を返すのは、launchd 上で動いているプロセスが、
// その状態 JSON を書いた本人 (pid が同じ) である場合だけにする。
// svc: "" = 突き合わせない (状態 JSON だけで答える) / "notrunning" / "running:PID"。note は表示する注意 (無ければ空)。
func reconcileService(code int, d *statusDoc, svc string) (rc int, note string, err error) {
	switch {
	case svc == "":
		return code, "", nil
	case svc == "notrunning":
		if code == rcStatusConnected || code == rcStatusNoSession {
			return rcStatusDown, fmt.Sprintf("注意: 状態 JSON は新しい (pid=%d が書いた) が、launchd の上ではサービスが動いていない。止めた直後か、手で起動した別の実行が書いたもの。「動いていない」として扱う", d.PID), nil
		}
		return code, "", nil
	}
	p, ok := strings.CutPrefix(svc, "running:")
	var pid int
	if _, perr := fmt.Sscanf(p, "%d", &pid); !ok || perr != nil || pid <= 0 || fmt.Sprint(pid) != p {
		return 0, "", fmt.Errorf("-launchd %q は notrunning か running:PID の形でない", svc)
	}
	if d.PID != pid {
		return rcStatusUnknown, fmt.Sprintf("注意: launchd の上で動いているのは pid=%d だが、状態 JSON を書いたのは pid=%d。起動し直した直後でまだ状態を書いていないか、始められずに再起動を繰り返している (記録と launchd.log を見る)", pid, d.PID), nil
	}
	return code, "", nil
}

// cmdStatus は状態 JSON を人が読む形で出す (lovyanvpnctl status が呼ぶ)。
// 終了コード: rcStatusConnected ほか。-launchd を付けると、サービスの実際の状態と突き合わせる (reconcileService)。
func cmdStatus(args []string) int {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	varDir := fs.String("var", "", "状態ディレクトリ")
	raw := fs.Bool("json", false, "状態 JSON をそのまま出す")
	svc := fs.String("launchd", "", "launchd 上のサービスの状態 (notrunning または running:PID)。指定すると、状態 JSON と突き合わせて終了コードを決める")
	fs.Parse(args)
	if *varDir == "" {
		fmt.Fprintln(os.Stderr, "usage: lovyanvpn status -var DIR [-json] [-launchd notrunning|running:PID]")
		return 2
	}
	path := filepath.Join(*varDir, statusName)
	d, err := readStatus(path)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Printf("状態: 不明 (%s が無い。serve がまだトンネルを立ち上げていない)\n", path)
		} else {
			fmt.Printf("状態: 不明 (%s を読めない: %v)\n", path, err)
		}
		return rcStatusUnknown
	}
	now := time.Now()
	rc, note, err := reconcileService(statusCode(d, now), d, *svc)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if *raw {
		b, _ := json.MarshalIndent(d, "", "  ")
		fmt.Println(string(b))
	} else {
		fmt.Print(formatStatus(d, now))
		if note != "" {
			fmt.Println(note)
		}
	}
	return rc
}

func formatStatus(d *statusDoc, now time.Time) string {
	var b strings.Builder
	p := func(k, format string, a ...any) { fmt.Fprintf(&b, "%-14s %s\n", k+":", fmt.Sprintf(format, a...)) }
	stale, age := statusStale(d, now)
	switch {
	case d.State == stateCleanupFailed:
		p("状態", "停止 — 片付けに失敗して終了した (feth が残っている可能性。次の起動の最初に回収を試みる。最後の更新 %s)", d.UpdatedAt)
		p("  失敗の理由", "%s", d.CleanupError)
	case d.State != stateRunning:
		p("状態", "停止 (片付けて終了した。最後の更新 %s)", d.UpdatedAt)
	case stale && age < 0:
		p("状態", "不明 — 状態 JSON の更新の時刻が今より %s 先 (時計が戻された。書き直されないので、プロセスが動いていない可能性。pid=%d)", (-age).Round(time.Second), d.PID)
	case stale:
		p("状態", "不明 — 状態 JSON の更新が %s 前で止まっている (プロセスが動いていない可能性。pid=%d)", age.Round(time.Second), d.PID)
	case d.Established && d.dataPlaneDown():
		what := "止まっている"
		if d.DataPlane.WriteState == dpError && (d.DataPlane.State == dpOK || d.DataPlane.State == dpError) {
			what = "書き込みに失敗し続けている"
		}
		p("状態", "接続中だが通信できない — 鍵はあるが、データ面 (feth + BPF) が%s (dataplane=%s)", what, d.DataPlane.State)
	case d.Established:
		p("状態", "接続中")
	default:
		p("状態", "未接続 (動いているが、使える鍵世代が無い)")
	}
	p("版", "%s src=%s pid=%d role=%s", d.Version, d.Src, d.PID, d.Role)
	if d.Profile != "" { // 古い版が書いた内容には無い
		p("プロファイル", "%s (この実行が起動時に読んだもの。在るもの: %s)", d.Profile, strings.Join(d.Profiles, " "))
	}
	p("起動", "%s (稼働 %d 秒)", d.StartedAt, d.UptimeSec)
	peer := d.Peer
	if peer == "" {
		peer = "(まだ無い)"
	}
	p("相手", "%s", peer)
	if d.SessionAgeSec != nil {
		p("鍵世代", "%d 個目、できてから %d 秒", d.HandshakesOK, *d.SessionAgeSec)
	} else {
		p("鍵世代", "なし")
	}
	p("復帰の検出", "%d 回", d.WakeCount)
	p("インターフェース", "%s (%s) / %s", d.HostIf, d.Overlay, d.CarrierIf)
	if d.EffectiveMTU > 0 || d.MTU > 0 {
		eff, cfgMTU := d.EffectiveMTU, d.MTU
		if eff == 0 {
			eff = cfgMTU
		}
		if cfgMTU > 0 && eff != cfgMTU {
			p("MTU", "%d (実効 / 設定上限 %d)", eff, cfgMTU)
		} else {
			p("MTU", "%d", eff)
		}
	}
	it := d.InitTS
	if !it.Applicable {
		p("受理時刻", "対象外 (initiator)")
	} else {
		note := ""
		switch it.State {
		case initTSCorrupt, initTSUnreadable:
			note = " ← 劣化: ファイルを使えない。再起動のあと、過去の開始の再送を入口で落とせない"
		case initTSNone:
			note = " (ファイルがまだ無い。最初に開始を受理したときに作る)"
		}
		p("受理時刻", "state=%s%s", it.State, note)
		if it.FloorTime != "" {
			p("  floor", "%s (%s ns、相手の時計)", it.FloorTime, it.FloorNS)
		} else {
			p("  floor", "なし")
		}
		save := it.LastSave
		switch it.LastSave {
		case "none":
			save = "起動してからまだ保存していない"
		case "ok":
			save = "成功 (" + it.LastSaveAt + ")"
		case "error":
			save = "失敗 (" + it.LastSaveAt + ") " + it.LastSaveError + " ← 劣化: 保存できていない"
		}
		p("  最後の保存", "%s", save)
		p("  保存の回数", "成功 %d / 失敗 %d", it.SaveOKCount, it.SaveErrorCount)
	}
	if dp := d.DataPlane; dp != nil {
		note := ""
		switch dp.State {
		case dpRecovering:
			note = " ← 劣化: BPF がインターフェースから外れた。付け直しの途中"
		case dpError:
			note = " ← 劣化: 搬送側の読み取りが失敗し続けている"
			if dp.WriteState == dpError {
				note = " ← 劣化: 搬送側への書き込みが失敗し続けている (相手から届いたフレームをホスト側へ渡せていない。次に書き込みが通るまでこの状態)"
			}
		case dpFailed:
			note = " ← 回復をあきらめた (この実行は終了する。常駐では launchd が起動し直す)"
		}
		p("データ面", "state=%s%s", dp.State, note)
		p("  デバイス", "%s carrier_ifindex=%d (結び付け %s)", dp.Device, dp.CarrierIfindex, dp.AttachedAt)
		p("  失敗の回数", "読み取り %d / 書き込み %d / 付け直し 成功 %d・失敗 %d", dp.ReadErrorCount, dp.WriteErrorCount, dp.ReattachCount, dp.ReattachFailCount)
		if dp.WriteState != "" { // 古い版が書いた内容には無い
			p("  書き込み", "state=%s (続けて失敗 %d 回 / 劣化に入った回数 %d)", dp.WriteState, dp.WriteFailRun, dp.WriteDegradedCount)
		}
		if dp.LastError != "" {
			p("  最後の失敗", "%s (%s)", dp.LastError, dp.LastErrorAt)
		}
		if dp.FailReason != "" {
			p("  あきらめた理由", "%s", dp.FailReason)
		}
	}
	if lg := d.Log; lg.WriteErrorCount == 0 && lg.RotateErrorCount == 0 {
		p("記録", "書き込みの失敗なし")
	} else {
		p("記録", "書き込みの失敗 %d 回 / 切り替えの失敗 %d 回 ← 劣化: 記録に抜けがあるか、切り替えられずに大きくなっている", lg.WriteErrorCount, lg.RotateErrorCount)
		p("  最後の失敗", "%s (%s)", lg.LastError, lg.LastErrorAt)
	}
	return b.String()
}
