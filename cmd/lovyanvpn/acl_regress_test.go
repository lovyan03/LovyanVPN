package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// addACL は path に ACL の項目を 1 つ足す (chmod +a)。
func addACL(t *testing.T, path, entry string) {
	t.Helper()
	if out, err := exec.Command("/bin/chmod", "+a", entry, path).CombinedOutput(); err != nil {
		t.Fatalf("chmod +a %q %s: %v %s", entry, path, err, out)
	}
}

func clearACL(t *testing.T, path string) {
	t.Helper()
	if out, err := exec.Command("/bin/chmod", "-N", path).CombinedOutput(); err != nil {
		t.Fatalf("chmod -N %s: %v %s", path, err, out)
	}
}

// 管理下の場所の検査は、権限 (mode) が 700 / 600 でも、ACL が管理者以外に権限を与えていれば通さない。
// macOS のアクセス権は mode と ACL の両方で決まるので、mode だけを見ると次の 3 通りを見落とす。
// どの fixture も、ACL を付ける前は検査を通ることを先に確かめる (拒否の理由が ACL であることを固定する)。
func TestCheckManagedRejectsGrantingACL(t *testing.T) {
	me := uint32(os.Geteuid())
	base := realTemp(t)
	file := func(dir, name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	passes := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: ACL を付ける前から通らない (fixture の誤り): %v", what, err)
		}
	}
	rejects := func(what string, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s: 通した (mode は正しいが、ACL が管理者以外に権限を与えている)", what)
		} else if !strings.Contains(err.Error(), "ACL") {
			t.Errorf("%s: 拒否の理由が ACL でない: %v", what, err)
		}
	}

	// 1. 書き込みを許す ACL が途中の要素 (親) に付いている: その利用者は、下の名前を消して付け替えられる。
	parent := mkdir(t, filepath.Join(base, "parent"), 0o755)
	under := mkdir(t, filepath.Join(parent, "etc"), 0o700)
	passes("親 (755) の下の 700", checkManaged(under, me))
	addACL(t, parent, "everyone allow add_file,search,add_subdirectory,delete_child")
	rejects("書き込みを許す ACL が付いた親の下", checkManaged(under, me))
	// 対象のディレクトリ自体 (700) に付いている場合も同じ
	self := mkdir(t, filepath.Join(base, "self"), 0o700)
	passes("700", checkManaged(self, me))
	addACL(t, self, "everyone allow add_file,search,add_subdirectory,delete_child")
	rejects("書き込みを許す ACL が付いた 700", checkManaged(self, me))

	// 2. 探索を許す ACL がディレクトリに、読み取りを許す ACL が鍵のファイルに付いている: mode 700 / 600 のまま、鍵を読める。
	etc := mkdir(t, filepath.Join(base, "etc"), 0o700)
	key := file(etc, "private.key")
	passes("700 のディレクトリ", checkManaged(etc, me))
	passes("600 のファイル", checkManagedFiles(etc, me))
	addACL(t, etc, "everyone allow search")
	addACL(t, key, "everyone allow read")
	rejects("探索を許す ACL が付いた 700", checkManaged(etc, me))
	rejects("読み取りを許す ACL が付いた 600", checkManagedFiles(etc, me))

	// 3. 継承だけを指定した ACL: ディレクトリ自体には効かないが、中に新しく作るファイルへ写る。
	inh := mkdir(t, filepath.Join(base, "inherit"), 0o700)
	passes("700 のディレクトリ", checkManaged(inh, me))
	addACL(t, inh, "everyone allow read,file_inherit,only_inherit")
	rejects("継承する ACL が付いた 700", checkManaged(inh, me))
	fresh := file(inh, "psk.key") // 作った時点で、読み取りを許す項目を継承している
	clearACL(t, inh)              // ディレクトリの項目だけを外す → 残るのは、継承で付いたファイルの項目
	passes("ACL を外した 700", checkManaged(inh, me))
	rejects("継承で読み取りを許す ACL が付いた新しいファイル ("+filepath.Base(fresh)+")", checkManagedFiles(inh, me))
}
