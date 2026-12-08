package bpf

/*
#include <sys/types.h>
#include <sys/time.h>
#include <sys/ioctl.h>
#include <sys/socket.h>
#include <net/if.h>
#include <net/bpf.h>
#include <net/ndrv.h>
#include <string.h>
#include <unistd.h>
#include <errno.h>
#include <stdlib.h>

// 失敗した段の番号 (負値) を返し、errno は呼び出し側が読む。
static int ov_bpf_setup(int fd, const char *ifname, unsigned int want_buflen,
                        int timeout_ms, unsigned int *got_buflen) {
	unsigned int v;
	struct ifreq ifr;
	struct timeval tv;

	v = want_buflen;
	(void)ioctl(fd, BIOCSBLEN, &v);            // 上限超えは丸められる。実際の値は下で読む
	memset(&ifr, 0, sizeof(ifr));
	strlcpy(ifr.ifr_name, ifname, sizeof(ifr.ifr_name));
	if (ioctl(fd, BIOCSETIF, &ifr) != 0) return -1;
	v = 1;
	if (ioctl(fd, BIOCIMMEDIATE, &v) != 0) return -2;
	v = 0;                                     // 自分が出したフレームを読み戻さない
	if (ioctl(fd, BIOCSSEESENT, &v) != 0) return -3;
	v = 1;                                     // 送信元 MAC を書いたまま出す
	if (ioctl(fd, BIOCSHDRCMPLT, &v) != 0) return -4;
	tv.tv_sec = timeout_ms / 1000;
	tv.tv_usec = (timeout_ms % 1000) * 1000;
	if (ioctl(fd, BIOCSRTIMEOUT, &tv) != 0) return -5;
	if (ioctl(fd, BIOCGBLEN, &v) != 0) return -6;
	*got_buflen = v;
	return 0;
}

static int ov_bpf_promisc(int fd) { return ioctl(fd, BIOCPROMISC, NULL); }

static int ov_bpf_stats(int fd, unsigned int *recv, unsigned int *drop) {
	struct bpf_stat st;
	if (ioctl(fd, BIOCGSTATS, &st) != 0) return -1;
	*recv = st.bs_recv;
	*drop = st.bs_drop;
	return 0;
}

static int ov_ndrv_open(const char *ifname) {
	struct sockaddr_ndrv nd;
	int fd = socket(AF_NDRV, SOCK_RAW, 0);
	if (fd < 0) return -1;
	memset(&nd, 0, sizeof(nd));
	nd.snd_len = sizeof(nd);
	nd.snd_family = AF_NDRV;
	strlcpy((char *)nd.snd_name, ifname, sizeof(nd.snd_name));
	if (bind(fd, (struct sockaddr *)&nd, sizeof(nd)) != 0 ||
	    connect(fd, (struct sockaddr *)&nd, sizeof(nd)) != 0) {
		int e = errno;
		close(fd);
		errno = e;
		return -2;
	}
	return fd;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"
)

// ReadTimeoutMS は read が空で返るまでの上限。読み手はこの間隔で停止要求を確かめられる。
const ReadTimeoutMS = 200

// Handle はインターフェース 1 本に結び付けた BPF デバイス。
type Handle struct {
	fd     int
	Dev    string // /dev/bpfN
	Ifname string
	buf    []byte
}

// Open は空いている /dev/bpfN を開いて ifname に結び付ける。
// 即時モード・自送信フレームを読まない (BIOCSSEESENT=0)・ヘッダ完成済み (BIOCSHDRCMPLT=1)。
func Open(ifname string) (*Handle, error) {
	fd := -1
	dev := ""
	var lastErr error
	for i := 0; i < 256; i++ {
		dev = fmt.Sprintf("/dev/bpf%d", i)
		f, err := syscall.Open(dev, syscall.O_RDWR, 0)
		if err == nil {
			fd = f
			break
		}
		lastErr = err
		if errors.Is(err, syscall.EBUSY) {
			continue
		}
		return nil, fmt.Errorf("open %s: %w", dev, err)
	}
	if fd < 0 {
		return nil, fmt.Errorf("空いている /dev/bpf が無い: %v", lastErr)
	}
	cname := C.CString(ifname)
	defer C.free(unsafe.Pointer(cname))
	var got C.uint
	rc, err := C.ov_bpf_setup(C.int(fd), cname, 512*1024, ReadTimeoutMS, &got)
	if rc != 0 {
		syscall.Close(fd)
		stage := map[C.int]string{-1: "BIOCSETIF", -2: "BIOCIMMEDIATE", -3: "BIOCSSEESENT",
			-4: "BIOCSHDRCMPLT", -5: "BIOCSRTIMEOUT", -6: "BIOCGBLEN"}[rc]
		return nil, fmt.Errorf("%s (%s) %s: %w", dev, ifname, stage, err)
	}
	return &Handle{fd: fd, Dev: dev, Ifname: ifname, buf: make([]byte, int(got))}, nil
}

// Promisc は無差別モードにする。feth では BPF の受信に必須ではないので、失敗は呼び出し側で記録に留める。
func (h *Handle) Promisc() error {
	if rc, err := C.ov_bpf_promisc(C.int(h.fd)); rc != 0 {
		return err
	}
	return nil
}

// BufLen はカーネルが決めた読み取りバッファ長。
func (h *Handle) BufLen() int { return len(h.buf) }

// ReadFrames は 1 回 read し、入っていたフレームごとに fn を呼ぶ。
// タイムアウトで何も無ければ 0 件で返る。fn に渡すスライスは次の ReadFrames で上書きされる。
func (h *Handle) ReadFrames(fn func(frame []byte)) (int, error) {
	for {
		n, err := syscall.Read(h.fd, h.buf)
		if err != nil {
			if errors.Is(err, syscall.EINTR) || errors.Is(err, syscall.EAGAIN) {
				continue
			}
			return 0, err
		}
		if n <= 0 {
			return 0, nil
		}
		return Walk(h.buf[:n], fn), nil
	}
}

// WriteFrame は Ethernet フレーム 1 個をインターフェースから送出する。
func (h *Handle) WriteFrame(frame []byte) error {
	return writeAll(h.fd, frame)
}

// Stats は BIOCGSTATS (受信数とバッファあふれによる取りこぼし数)。
func (h *Handle) Stats() (recv, drop uint32, err error) {
	var r, d C.uint
	if rc, e := C.ov_bpf_stats(C.int(h.fd), &r, &d); rc != 0 {
		return 0, 0, e
	}
	return uint32(r), uint32(d), nil
}

func (h *Handle) Close() error { return syscall.Close(h.fd) }

// Ndrv は AF_NDRV の raw ソケットによる送出口 (BPF の write が feth で通らない場合の代替)。
type Ndrv struct{ fd int }

func OpenNdrv(ifname string) (*Ndrv, error) {
	cname := C.CString(ifname)
	defer C.free(unsafe.Pointer(cname))
	fd, err := C.ov_ndrv_open(cname)
	if fd < 0 {
		return nil, fmt.Errorf("AF_NDRV (%s): %w", ifname, err)
	}
	return &Ndrv{fd: int(fd)}, nil
}

func (n *Ndrv) WriteFrame(frame []byte) error { return writeAll(n.fd, frame) }
func (n *Ndrv) Close() error                  { return syscall.Close(n.fd) }

func writeAll(fd int, frame []byte) error {
	for {
		n, err := syscall.Write(fd, frame)
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return err
		}
		if n != len(frame) {
			return fmt.Errorf("short write %d/%d", n, len(frame))
		}
		return nil
	}
}
