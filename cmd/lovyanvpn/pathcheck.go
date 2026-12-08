package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// pathcheck は、導入先の経路が「管理者だけが変えられるもの」かを調べる。何も作らない・変えない。
// install.sh と uninstall.sh が、最初の書き込み・所有者や権限の変更・削除より前に呼ぶ。そこで見つかった不正な残り
// (symlink の導入先、他人が書ける・ACL で書ける途中の要素、他人のファイル) には、root の権限で触れずに止まる。
// 判定は serve が起動のたびに行う検査 (checkManaged ほか) と同じ関数で行う。シェルで別に書くと基準がずれる。
//
//	lovyanvpn pathcheck -owner UID 種類=パス ...
//
// 種類 (どれも、パスは絶対パスで . や .. を含まない書き方):
//
//	chain    / からパスまでの「在る」要素がすべて、symlink でない実物のディレクトリで、所有者が root か管理者、
//	         グループ・他人が書けず、権限を与える ACL の項目が無い。まだ無い要素から下は調べない
//	dir      無ければよい。在れば、管理者が所有する実物のディレクトリで、グループ・他人が書けず、ACL も同じ
//	private  無ければよい。在れば、dir の条件に加えて、グループ・他人に権限が無い (700)
//	file     無ければよい。在れば、管理者が所有する通常ファイルで、グループ・他人が書けず、ACL も同じ
//	files    パス (ディレクトリ) が在れば、中身がすべて、管理者が所有する 600 の通常ファイルで、ACL も同じ
//	etc      files と同じ。ただし profiles という名前の 1 つだけは、管理者が所有する 700 の実物のディレクトリで、
//	         その中身がすべて 600 の通常ファイル (常駐用の設定ディレクトリ用。serve の検査と同じ = checkEtcFiles)
//	entries  パス (ディレクトリ) が在れば、中身がすべて、symlink でなく、管理者が所有し、グループ・他人が書けず、ACL も同じ
//
// dir・private・file・files・etc・entries は、パスの途中の要素を調べない (先に chain で調べる)。
// 終了コード: 0 = すべて通った / 1 = 通らないものがある (理由を 1 行ずつ標準出力に出す) / 2 = 使い方の誤り
func cmdPathCheck(args []string) int {
	fs := flag.NewFlagSet("pathcheck", flag.ExitOnError)
	owner := fs.Int("owner", -1, "管理者の uid (実際の導入では 0)")
	fs.Parse(args)
	if *owner < 0 || fs.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: lovyanvpn pathcheck -owner UID chain|dir|private|file|files|etc|entries=PATH ...")
		return 2
	}
	rc := 0
	for _, spec := range fs.Args() {
		kind, path, ok := strings.Cut(spec, "=")
		if !ok {
			fmt.Fprintf(os.Stderr, "pathcheck: %q は 種類=パス の形でない\n", spec)
			return 2
		}
		known, err := pathCheck(kind, path, uint32(*owner))
		if !known {
			fmt.Fprintf(os.Stderr, "pathcheck: 知らない種類 %q\n", kind)
			return 2
		}
		if err != nil {
			fmt.Printf("%v\n", err)
			rc = 1
		}
	}
	return rc
}

func pathCheck(kind, path string, owner uint32) (known bool, err error) {
	if kind == "chain" {
		return true, checkChain(path, owner, false)
	}
	if err := cleanAbs(path); err != nil {
		return true, err
	}
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		switch kind {
		case "dir", "private", "file", "files", "etc", "entries":
			return true, nil
		}
		return false, nil
	}
	switch kind {
	case "dir":
		return true, checkOwnedDir(path, owner, false)
	case "private":
		return true, checkOwnedDir(path, owner, true)
	case "file":
		return true, checkOwnedFile(path, owner, false)
	case "files":
		return true, checkManagedFiles(path, owner)
	case "etc":
		return true, checkEtcFiles(path, owner)
	case "entries":
		return true, checkEntries(path, owner)
	}
	return false, nil
}

// checkEntries は、ディレクトリの中身がすべて、symlink でなく、所有者が owner で、グループ・他人が書けず、
// 権限を与える ACL の項目が無いことを確かめる (状態ディレクトリの残り用。通常ファイルであることまでは求めない)。
func checkEntries(dir string, owner uint32) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("%s を調べられない: %w", dir, err)
	}
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		st, err := os.Lstat(p)
		if os.IsNotExist(err) {
			continue // 一覧を取ったあとに消えた (動いている serve の、状態 JSON の一時ファイル)
		}
		if err != nil {
			return fmt.Errorf("%s を調べられない: %w", p, err)
		}
		switch {
		case st.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("%s が symlink", p)
		case st.Sys().(*syscall.Stat_t).Uid != owner:
			return fmt.Errorf("%s の所有者 (uid %d) が管理者 (uid %d) でない", p, st.Sys().(*syscall.Stat_t).Uid, owner)
		case st.Mode().Perm()&0o022 != 0:
			return fmt.Errorf("%s の権限 %04o は、グループか他人が書ける", p, st.Mode().Perm())
		}
		if err := checkACL(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
