//go:build cgo && !android

package pgparse

/*
#define _GNU_SOURCE
#include <pthread.h>

// The native parser copies trees by recursion. musl gives a thread 128 KiB of
// stack, which a few hundred chained operators overflow. This makes 8 MiB,
// the usual size with glibc, the least that a thread gets. It runs before the
// Go runtime starts, so it applies to all of its threads but the
// main one.
__attribute__((constructor)) static void sqlf_thread_stack(void) {
	const size_t want = 8 << 20;
	pthread_attr_t attr;
	size_t size;
	if (pthread_attr_init(&attr) != 0)
		return;
	if (pthread_attr_getstacksize(&attr, &size) == 0 && size < want &&
	    pthread_attr_setstacksize(&attr, want) == 0)
		pthread_setattr_default_np(&attr);
	pthread_attr_destroy(&attr);
}
*/
import "C"
