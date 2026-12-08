// Package initts は、responder が受理した開始メッセージの時刻の最大値をファイルに残す。
//
// responder は「前回受理したものより時刻が進んだ開始メッセージ」だけを DH の計算へ進める。この時刻をプロセスの中に
// しか持たないと、再起動の直後は、過去に受理された開始メッセージの写しを古い順に流されたときに、写しの数だけ
// 処理枠を使われる。ファイルに残した値を起動時に読めば、過去に受理されたものは再起動後も入口で落とせる。
//
// 残す値は相手 (initiator) の壁時計の時刻で、この端末の時計とは比べない (起動直後は自機の時計が合っていないことがある)。
// 相手の時計が大きく進んだ状態で 1 度でも受理すると、相手の時計が正しい値へ戻ったあとの開始メッセージは、
// 時刻がその値を超えるまで拒否される。その場合はこのファイルを消して responder を起動し直す (時刻の状態なしで始まる)。
package initts

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// FileName は設定ディレクトリの中での名前。鍵ではない (中身は時刻 1 個)。
const FileName = "init-ts.state"

const magic = "ownvpn-init-ts v1"

// ErrCorrupt はファイルはあるが中身を読み取れないことを表す。
var ErrCorrupt = errors.New("受理時刻のファイルの中身を読み取れない")

// maxLen は正しい形式のファイルの最大の長さ (magic + 空白 + 20 桁 + 改行)。
const maxLen = len(magic) + 1 + 20 + 1

// saveMu は、このプロセスの中の Save を 1 つずつにする (読んで比べてから書くまでを分けない)。
// 別のプロセスとの間は守らない: 同じファイルへ書く responder は 1 つだけ、が呼び出し側の前提。
var saveMu sync.Mutex

// Load はファイルの値を返す。ファイルが無ければ os.IsNotExist を満たすエラー、中身が形式どおりでなければ ErrCorrupt。
//
// path そのものが symlink のとき、通常ファイルでないとき (ディレクトリ・FIFO など) は、読まずに ErrCorrupt を返す。
// このファイルを作るのは Save だけで、Save は必ず通常ファイルを置く。それ以外のものが在るなら誰かが置いたもので、
// その先の値で受け付ける範囲を決めない。親ディレクトリの側の symlink はここでは調べない (管理ディレクトリの
// 所有と権限は呼び出し側が守る)。
func Load(path string) (uint64, error) {
	// O_NOFOLLOW: 最後の要素が symlink なら開かない (ELOOP)。O_NONBLOCK: FIFO でも開く時点で待たされない。
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return 0, fmt.Errorf("%w (symlink)", ErrCorrupt)
		}
		return 0, err
	}
	defer f.Close()
	st, err := f.Stat() // 開いたものを調べる (名前で調べ直すと、その間に入れ替えられる)
	if err != nil {
		return 0, err
	}
	if !st.Mode().IsRegular() {
		return 0, fmt.Errorf("%w (通常ファイルでない: %s)", ErrCorrupt, st.Mode().Type())
	}
	// 上限より 1 バイト多く読み、上限を超えていたら中身を見ずに拒否する。超えた分を切り捨てて読むと、
	// 「正しい形式の先頭 + 後ろに続く別のデータ」を正常と判定してしまう (数値は先頭の 0 を許すので、桁を増やして
	// 改行を上限の内側に置ける)。
	b, err := io.ReadAll(io.LimitReader(f, int64(maxLen)+1))
	if err != nil {
		return 0, err
	}
	if len(b) > maxLen {
		return 0, fmt.Errorf("%w (%d バイトより長い)", ErrCorrupt, maxLen)
	}
	return parse(b)
}

func parse(b []byte) (uint64, error) {
	rest, ok := strings.CutPrefix(string(b), magic+" ")
	if !ok || !strings.HasSuffix(rest, "\n") {
		return 0, fmt.Errorf("%w (%d バイト)", ErrCorrupt, len(b))
	}
	v, err := strconv.ParseUint(strings.TrimSuffix(rest, "\n"), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w (%d バイト)", ErrCorrupt, len(b))
	}
	return v, nil
}

// Save は値を残す。残るのは最大値: ファイルに既に ts 以上の値があれば何も書かない (値を戻さない)。
// 値を下げる方法は、ファイルを消すことだけ。
//
// 書き方: path と同じディレクトリに、毎回新しい名前の一時ファイルを「無ければ作る」(O_EXCL、0600) で作り、
// 書いて fsync してから rename で置き換え、最後にディレクトリを fsync する。途中で止まっても path に見えるのは
// 「前の値」か「新しい値」のどちらかで、書きかけは見えない。
//
//   - 決まった名前の一時ファイルは使わない。以前の版は path+".tmp" を開いていたので、そこに symlink が在ると
//     その先を書き換え、通常ファイルが在るとその権限を引き継いだ。この名前のものが残っていても、開かず、消さず、
//     無視する。新しい名前は O_EXCL で作るので、既に在るもの (symlink を含む) を開くことは無い。
//   - path が symlink などに替えられていても、rename はその名前自体を通常ファイルで置き換える (先は書き換えない)。
//   - ディレクトリの fsync に失敗した場合はエラーを返すが、値は置き換わっている (電源断のあとに残るかが未確認なだけ)。
//   - 途中で強制終了されると、一時ファイル (init-ts.state.*.tmp) が残ることがある。次の Save はそれを使わない。
//
// このプロセスの中の Save は 1 つずつ行う。別のプロセスが同じファイルへ書くことは想定していない (saveMu を参照)。
func Save(path string, ts uint64) error {
	saveMu.Lock()
	defer saveMu.Unlock()
	if cur, err := Load(path); err == nil && cur >= ts {
		return nil
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = fmt.Fprintf(f, "%s %d\n", magic, ts)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("値は置き換えたが、ディレクトリを同期できない: %w", err)
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}
