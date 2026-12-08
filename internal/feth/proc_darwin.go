package feth

import (
	"bytes"
	"errors"
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

// szomb は終了済みで親の回収待ちのプロセスの状態 (sys/proc.h の SZOMB)。
const szomb = 5

func commOf(k *unix.KinfoProc) string {
	b := k.Proc.P_comm[:]
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

// Process は pid の状態をカーネルに問い合わせる (外部コマンドは使わない)。
//   - 「死亡」と答えるのは、kill(pid, 0) が ESRCH を返したときと、終了済みで親の回収待ち (zombie) のときだけ。
//   - プロセスは居るのに情報を取れない等、確かめられないときは「不明」。
//   - 開始識別はプロセスの開始時刻 (秒.マイクロ秒)。同じ pid が再利用されると値が変わる。
func (realSystem) Process(pid int) ProcInfo {
	if pid <= 0 {
		return ProcInfo{Err: fmt.Errorf("pid=%d は不正", pid)}
	}
	gone := func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }
	if err := syscall.Kill(pid, 0); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return ProcInfo{State: ProcDead}
		}
		if !errors.Is(err, syscall.EPERM) { // EPERM は「居るが権限が無い」
			return ProcInfo{Err: fmt.Errorf("kill(%d, 0): %w", pid, err)}
		}
	}
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		if gone() { // 問い合わせの間に終了した
			return ProcInfo{State: ProcDead}
		}
		return ProcInfo{Err: fmt.Errorf("sysctl kern.proc.pid.%d: %w", pid, err)}
	}
	if int(k.Proc.P_pid) != pid {
		return ProcInfo{Err: fmt.Errorf("sysctl kern.proc.pid.%d が pid=%d を返した", pid, k.Proc.P_pid)}
	}
	if k.Proc.P_stat == szomb {
		return ProcInfo{State: ProcDead}
	}
	st := k.Proc.P_starttime
	if st.Sec == 0 {
		return ProcInfo{Err: fmt.Errorf("pid=%d の開始時刻を取れない", pid)}
	}
	return ProcInfo{State: ProcAlive, Comm: commOf(k), Start: fmt.Sprintf("%d.%06d", st.Sec, st.Usec)}
}

// Processes は稼働中の全プロセス (終了済みで回収待ちのものを除く) を返す。
func (realSystem) Processes() ([]Proc, error) {
	ks, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, fmt.Errorf("sysctl kern.proc.all: %w", err)
	}
	if len(ks) == 0 {
		return nil, errors.New("sysctl kern.proc.all が空の一覧を返した")
	}
	out := make([]Proc, 0, len(ks))
	for i := range ks {
		if ks[i].Proc.P_stat == szomb {
			continue
		}
		out = append(out, Proc{PID: int(ks[i].Proc.P_pid), Comm: commOf(&ks[i])})
	}
	return out, nil
}
