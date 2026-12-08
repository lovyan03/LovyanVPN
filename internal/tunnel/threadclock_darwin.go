package tunnel

/*
#include <stdint.h>
#include <time.h>

static uint64_t thread_cpu_ns(void) {
	struct timespec ts;
	if (clock_gettime(CLOCK_THREAD_CPUTIME_ID, &ts) != 0) return 0;
	return (uint64_t)ts.tv_sec * 1000000000 + ts.tv_nsec;
}
*/
import "C"

func threadCPUTime() uint64 { return uint64(C.thread_cpu_ns()) }
