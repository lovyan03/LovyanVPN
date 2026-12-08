// 試験専用: このプロセスから見える壁時計 (CLOCK_REALTIME) だけを 1 時間進める。単調時刻には触れない。
//
// realwake_test.go が dylib にして、DYLD_INSERT_LIBRARIES で試験の子プロセスへ差し込む。環境変数
// LOVYANVPN_WALLSHIFT_MARKER の名前のファイルが在る間だけ進める (子プロセスが、ファイルを作ることで「スリープからの
// 復帰」の瞬間を決める)。製品のバイナリには入らない。
#include <stdlib.h>
#include <time.h>
#include <unistd.h>

static int shifted_clock_gettime(clockid_t id, struct timespec *ts) {
  int r = clock_gettime(id, ts);
  if (r == 0 && id == CLOCK_REALTIME) {
    const char *marker = getenv("LOVYANVPN_WALLSHIFT_MARKER");
    if (marker && access(marker, F_OK) == 0) ts->tv_sec += 3600;
  }
  return r;
}

__attribute__((used, section("__DATA,__interpose"))) static struct {
  const void *replacement, *original;
} interposers[] = {{(const void *)shifted_clock_gettime, (const void *)clock_gettime}};
