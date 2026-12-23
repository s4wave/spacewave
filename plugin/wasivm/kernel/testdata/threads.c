// threads.c is the guest of the kernel's thread tests. It runs the scenario
// named by its first argument and prints what the test expects. build.sh
// compiles it to threads.wasm.

typedef unsigned char u8;
typedef unsigned short u16;
typedef unsigned int u32;
typedef unsigned long long u64;
typedef long long i64;

#define IMPORT(mod, name) __attribute__((import_module(mod), import_name(name)))

IMPORT("wasi_snapshot_preview1", "args_sizes_get") int args_sizes_get(u32 *argc, u32 *size);
IMPORT("wasi_snapshot_preview1", "args_get") int args_get(char **argv, char *buf);
IMPORT("wasi_snapshot_preview1", "fd_read") int fd_read(int fd, void *iovs, u32 n, u32 *done);
IMPORT("wasi_snapshot_preview1", "fd_write") int fd_write(int fd, void *iovs, u32 n, u32 *done);
IMPORT("wasi_snapshot_preview1", "poll_oneoff") int poll_oneoff(void *in, void *out, u32 n, u32 *events);
IMPORT("wasi_snapshot_preview1", "proc_exit") _Noreturn void proc_exit(int code);
IMPORT("wasi_snapshot_preview1", "sched_yield") int sched_yield(void);

IMPORT("env", "pipe") int pipe(int *fds);
IMPORT("env", "fork") int fork(void);
IMPORT("env", "getpid") int getpid(void);
IMPORT("env", "waitpid") int waitpid(int pid, int *status, int options);
IMPORT("env", "_exit") _Noreturn void _exit(int code);
IMPORT("env", "dup") int dup(int fd);
IMPORT("env", "chdir") int chdir(const char *path);
IMPORT("env", "execv") int execv(const char *path, char **argv);
IMPORT("env", "kill") int kill(int pid, int sig);
IMPORT("env", "sigaction") int sigaction(int sig, const void *act, void *old);
IMPORT("env", "sigprocmask") int sigprocmask(int how, const u64 *set, u64 *old);
IMPORT("env", "sigtimedwait") int sigtimedwait(const u64 *set, void *info, const void *timeout);

IMPORT("env", "__wasivm_thread_create") int thread_create(int (*entry)(void *), void *arg, void *stack, u32 size, u32 tls);
IMPORT("env", "__wasivm_thread_exit") _Noreturn void thread_exit(int retval);
IMPORT("env", "__wasivm_thread_join") int thread_join(int tid, int *retval);
IMPORT("env", "__wasivm_thread_detach") int thread_detach(int tid);
IMPORT("env", "__wasivm_thread_self") int thread_self(void);
IMPORT("env", "__wasivm_thread_yield") int thread_yield(void);
IMPORT("env", "__wasivm_thread_pointer") u32 thread_pointer(void);
IMPORT("env", "__wasivm_thread_set_pointer") void thread_set_pointer(u32 val);
IMPORT("env", "__wasivm_futex_wait") int futex_wait(volatile int *addr, int expected, i64 timeout);
IMPORT("env", "__wasivm_futex_wake") int futex_wake(volatile int *addr, int count);

// The errno values of the guest's numbering, which is WASI's.
#define EAGAIN 6
#define EBADF 8
#define EDEADLK 16
#define EFAULT 21
#define EINTR 27
#define EINVAL 28
#define ENOENT 44
#define ESRCH 71
#define ETIMEDOUT 73

#define MS 1000000LL

#define SIGUSR1 10
#define SIG_BLOCK 0
#define USR1_SET (1ULL << (SIGUSR1 - 1))

// The thread-local storage base, as a linker defines it for a guest built
// with threads, and its accessors. The kernel keeps one value per thread.
__asm__(".globaltype __tls_base, i32\n"
        "__tls_base:\n"
        ".globl tls_get\n"
        ".type tls_get,@function\n"
        "tls_get:\n"
        ".functype tls_get () -> (i32)\n"
        "global.get __tls_base\n"
        "end_function\n"
        ".globl tls_set\n"
        ".type tls_set,@function\n"
        "tls_set:\n"
        ".functype tls_set (i32) -> ()\n"
        "local.get 0\n"
        "global.set __tls_base\n"
        "end_function\n");
u32 tls_get(void);
void tls_set(u32 base);

// errno lives where the calling thread's pointer says once errno_per_thread
// is set, as in a C library that keeps it in the thread's control block. The
// kernel calls __errno_location to set the errno of a failed POSIX call, and
// that calls back into the kernel.
static int errno_fallback;
static volatile int errno_per_thread;

__attribute__((export_name("__errno_location"))) int *__errno_location(void) {
  if (!errno_per_thread) return &errno_fallback;
  return (int *)thread_pointer();
}

struct iovec {
  void *buf;
  u32 len;
};

static u32 slen(const char *s) {
  u32 n = 0;
  while (s[n]) n++;
  return n;
}

static int seq(const char *a, const char *b) {
  while (*a && *a == *b) a++, b++;
  return *a == *b;
}

static void put(const char *s) {
  struct iovec iov = {(void *)s, slen(s)};
  u32 done;
  fd_write(1, &iov, 1, &done);
}

static void putnum(int v) {
  char buf[12];
  int i = 11;
  u32 u = v < 0 ? -(u32)v : (u32)v;
  buf[i] = 0;
  do {
    buf[--i] = '0' + u % 10;
    u /= 10;
  } while (u);
  if (v < 0) buf[--i] = '-';
  put(buf + i);
}

// say prints "name=value\n".
static void say(const char *name, int v) {
  put(name);
  put("=");
  putnum(v);
  put("\n");
}

static _Noreturn void die(const char *why, int v) {
  put("FAIL ");
  say(why, v);
  proc_exit(99);
}

static void check(int ok, const char *why, int v) {
  if (!ok) die(why, v);
}

static int readfd(int fd, char *buf, u32 len) {
  struct iovec iov = {buf, len};
  u32 done = 0;
  int err = fd_read(fd, &iov, 1, &done);
  return err ? -err : (int)done;
}

static int writefd(int fd, const char *buf, u32 len) {
  struct iovec iov = {(void *)buf, len};
  u32 done = 0;
  int err = fd_write(fd, &iov, 1, &done);
  return err ? -err : (int)done;
}

// sleep_ns blocks in poll_oneoff on a relative monotonic clock.
static void sleep_ns(i64 ns) {
  u8 sub[48] = {0}, event[32];
  u32 events;
  *(u32 *)(sub + 16) = 1;
  *(u64 *)(sub + 24) = (u64)ns;
  poll_oneoff(sub, event, 1, &events);
}

// poll_read blocks in poll_oneoff until fd is readable or ns passed, and
// returns 1 when it is readable.
static int poll_read(int fd, i64 ns) {
  u8 subs[96] = {0}, events[64];
  u32 n = 0;
  *(u64 *)(subs + 0) = 1;
  subs[8] = 1;
  *(u32 *)(subs + 16) = (u32)fd;
  *(u64 *)(subs + 48) = 2;
  *(u32 *)(subs + 48 + 16) = 1;
  *(u64 *)(subs + 48 + 24) = (u64)ns;
  int err = poll_oneoff(subs, events, 2, &n);
  check(err == 0 && n >= 1, "poll", err);
  return *(u64 *)events == 1;
}

static int spawn(int (*entry)(void *), void *arg) {
  int tid = thread_create(entry, arg, 0, 0, 0);
  check(tid > 0, "thread_create", tid);
  return tid;
}

static int join(int tid) {
  int retval = -1;
  int err = thread_join(tid, &retval);
  check(err == 0, "thread_join", err);
  return retval;
}

// A lock and a condition variable on futex words, as a C library builds them.
// A lock word holds 0 when free, 1 when held and 2 when held with waiters.

static volatile int contended;

static void lock(volatile int *m) {
  if (*m == 0) {
    *m = 1;
    return;
  }
  for (;;) {
    int was = *m;
    *m = 2;
    if (was == 0) return;
    contended++;
    futex_wait(m, 2, -1);
  }
}

static void unlock(volatile int *m) {
  int was = *m;
  *m = 0;
  if (was == 2) futex_wake(m, 1);
}

static void cond_wait(volatile int *c, volatile int *m) {
  int seen = *c;
  unlock(m);
  futex_wait(c, seen, -1);
  lock(m);
}

static void cond_broadcast(volatile int *c) {
  *c = *c + 1;
  futex_wake(c, 1 << 30);
}

// Scenario join: threads run in turn on their own stacks and return values.

static char trace[64];
static volatile int trace_len;

// deep fills depth frames of this thread's stack, lets the other threads run
// at the deepest, then checks each frame. Threads that shared a stack would
// overwrite each other's frames, since each call goes to another depth.
__attribute__((noinline)) static void deep(int id, int depth, int round) {
  volatile char local[1024];
  char mark = (char)(id * 16 + depth + round);
  for (int i = 0; i < 1024; i++) local[i] = mark;
  if (depth > 1) {
    deep(id, depth - 1, round);
  } else {
    trace[trace_len++] = 'a' + id;
    thread_yield();
  }
  for (int i = 0; i < 1024; i++) check(local[i] == mark, "stack", id);
}

static int join_worker(void *arg) {
  int id = (int)(long)arg;
  thread_set_pointer(1000 + id);
  for (int round = 0; round < 3; round++) deep(id, (id + round) % 3 + 1, round);
  check(thread_pointer() == 1000 + (u32)id, "pointer", id);
  check(thread_self() != getpid(), "self", id);
  if (id == 2) thread_exit(222);
  return id * 10 + 7;
}

static int quick(void *arg) { return (int)(long)arg; }

static volatile int detach_gate;
static int wait_detach_gate(void *arg) {
  (void)arg;
  while (!detach_gate) futex_wait(&detach_gate, 0, -1);
  return 0;
}

static void scenario_join(void) {
  int tids[3];
  thread_set_pointer(77);
  check(thread_self() == getpid(), "main tid", thread_self());
  for (int i = 0; i < 3; i++) tids[i] = spawn(join_worker, (void *)(long)i);
  say("r0", join(tids[0]));
  say("r1", join(tids[1]));
  say("r2", join(tids[2]));
  put("trace=");
  put(trace);
  put("\n");
  check(thread_pointer() == 77, "main pointer", 0);

  // The errors of join and detach.
  say("join_self", thread_join(thread_self(), 0));
  say("join_gone", thread_join(tids[0], 0));
  detach_gate = 0;
  int tid = spawn(wait_detach_gate, 0);
  say("detach", thread_detach(tid));
  say("join_detached", thread_join(tid, 0));
  say("detach_twice", thread_detach(tid));
  detach_gate = 1;
  futex_wake(&detach_gate, 1);

  // An exited thread's stack serves the next thread.
  u32 pages = __builtin_wasm_memory_size(0);
  for (int i = 0; i < 100; i++) check(join(spawn(quick, (void *)(long)i)) == i, "reuse", i);
  say("grown", (int)(__builtin_wasm_memory_size(0) - pages));

  // A thread runs on a stack its creator supplies.
  static char own[8192];
  tid = thread_create(quick, (void *)5, own, sizeof own, 0);
  say("own_stack", join(tid));
}

// Scenario read: a thread blocks reading a pipe another thread then writes.

static int fds[2];

static int reader(void *arg) {
  char buf[16] = {0};
  int n = readfd(fds[0], buf, 15);
  put("read:");
  put(buf);
  put("\n");
  return n;
}

static void scenario_read(void) {
  check(pipe(fds) == 0, "pipe", 0);
  int tid = spawn(reader, 0);
  thread_yield();
  put("writing\n");
  writefd(fds[1], "hello", 5);
  say("n", join(tid));
}

// Scenario poll: a thread blocks in poll while another sleeps, then writes.

static int poller(void *arg) {
  int ready = poll_read(fds[0], 10000 * MS);
  say("ready", ready);
  return ready;
}

static void scenario_poll(void) {
  check(pipe(fds) == 0, "pipe", 0);
  int tid = spawn(poller, 0);
  sleep_ns(5 * MS);
  put("writing\n");
  writefd(fds[1], "x", 1);
  say("joined", join(tid));
}

// Scenario futex: producers and consumers share a bounded queue under a
// futex lock and wait on futex condition variables.

#define QUEUE 2
#define ITEMS 50

static volatile int mu, not_empty, not_full;
static volatile int queue[QUEUE], queued, produced_done;
static int producer(void *arg) {
  int base = (int)(long)arg;
  for (int i = 1; i <= ITEMS; i++) {
    lock(&mu);
    while (queued == QUEUE) cond_wait(&not_full, &mu);
    queue[queued++] = base + i;
    // Wake the consumers, then yield with the lock held, so they wait for
    // it.
    cond_broadcast(&not_empty);
    if (i % 7 == 0) thread_yield();
    unlock(&mu);
  }
  return 0;
}

static int consumer(void *arg) {
  int sum = 0;
  for (;;) {
    lock(&mu);
    while (queued == 0 && !produced_done) cond_wait(&not_empty, &mu);
    if (queued == 0) {
      unlock(&mu);
      return sum;
    }
    sum += queue[--queued];
    cond_broadcast(&not_full);
    unlock(&mu);
  }
}

static void scenario_futex(void) {
  int p0 = spawn(producer, (void *)0), p1 = spawn(producer, (void *)1000);
  int c0 = spawn(consumer, 0), c1 = spawn(consumer, 0);
  join(p0);
  join(p1);
  lock(&mu);
  produced_done = 1;
  cond_broadcast(&not_empty);
  unlock(&mu);
  say("sum", join(c0) + join(c1));
  say("contended", contended > 0);

  // A wait returns at once on another value and after its timeout.
  volatile int word = 3;
  say("mismatch", futex_wait(&word, 4, -1));
  say("timeout", futex_wait(&word, 3, 2 * MS));
  say("wake_none", futex_wake(&word, 1));
}

// Scenario many: threads block on pipes, futex words and clocks at once, and
// each wakes for its own event.

#define MANY 6

static int many_fds[MANY][2];
static volatile int many_words[MANY];
static volatile int woken, arrived;

static int pipe_waiter(void *arg) {
  int i = (int)(long)arg;
  char c = 0;
  arrived++;
  check(readfd(many_fds[i][0], &c, 1) == 1, "many read", i);
  woken++;
  return c;
}

static int futex_waiter(void *arg) {
  int i = (int)(long)arg;
  arrived++;
  while (many_words[i] == 0) futex_wait(&many_words[i], 0, -1);
  woken++;
  return many_words[i];
}

static int sleeper(void *arg) {
  arrived++;
  sleep_ns((1 + (int)(long)arg) * MS);
  woken++;
  return 1;
}

static void scenario_many(void) {
  int readers[MANY], waiters[MANY], sleepers[MANY], sum = 0;
  for (int i = 0; i < MANY; i++) {
    check(pipe(many_fds[i]) == 0, "pipe", i);
    readers[i] = spawn(pipe_waiter, (void *)(long)i);
    waiters[i] = spawn(futex_waiter, (void *)(long)i);
    sleepers[i] = spawn(sleeper, (void *)(long)i);
  }

  // Let every thread block, then wake them last to first. A thread runs
  // from its arrival to its blocking call without a switch.
  while (arrived < 3 * MANY) thread_yield();
  say("arrived", arrived);
  for (int i = MANY - 1; i >= 0; i--) {
    char c = 'A' + i;
    writefd(many_fds[i][1], &c, 1);
    many_words[i] = i + 1;
    futex_wake(&many_words[i], 1);
  }
  for (int i = 0; i < MANY; i++) sum += join(readers[i]) + join(waiters[i]) + join(sleepers[i]);
  say("woken", woken);
  say("sum", sum);
}

// Scenarios exit: the process ends while its other threads run or block.

static volatile int never;

static int block_read(void *arg) {
  char c;
  readfd(fds[0], &c, 1);
  die("read returned", 0);
}

static int block_futex(void *arg) {
  futex_wait(&never, 0, -1);
  die("futex returned", 0);
}

static int block_sleep(void *arg) {
  sleep_ns(3600 * 1000 * MS);
  die("sleep returned", 0);
}

static int spin(void *arg) {
  for (;;) thread_yield();
}

static int exit_from_thread(void *arg) {
  thread_yield();
  put("thread exits\n");
  proc_exit(9);
}

static void spawn_blocked(void) {
  check(pipe(fds) == 0, "pipe", 0);
  spawn(block_read, 0);
  spawn(block_futex, 0);
  spawn(block_sleep, 0);
  spawn(spin, 0);
  for (int i = 0; i < 5; i++) thread_yield();
}

static int last_thread(void *arg) {
  sleep_ns(2 * MS);
  put("last thread\n");
  return 0;
}

// Scenario fork: a thread that is not the first forks, and the child runs
// that thread alone.

static volatile int fork_tid, blocked_tid, side_effect;

static int forker(void *arg) {
  int pid = fork();
  if (pid == 0) {
    // The child is this thread alone, as its process's first thread.
    check(thread_self() == getpid(), "child tid", thread_self());
    check(thread_join(blocked_tid, 0) == -ESRCH, "child join", 0);
    // Its thread runs on the stack of a thread the child does not have.
    u32 pages = __builtin_wasm_memory_size(0);
    check(join(spawn(quick, (void *)31)) == 31, "child thread", 0);
    check(__builtin_wasm_memory_size(0) == pages, "child stack", 0);
    put("child\n");
    _exit(42);
  }
  int status = 0;
  check(waitpid(pid, &status, 0) == pid, "waitpid", pid);
  say("status", status >> 8);
  return 5;
}

static int fork_bystander(void *arg) {
  char c = 0;
  readfd(fds[0], &c, 1);
  side_effect++;
  return c;
}

static void scenario_fork(void) {
  check(pipe(fds) == 0, "pipe", 0);
  blocked_tid = spawn(fork_bystander, 0);
  thread_yield();
  fork_tid = spawn(forker, 0);
  say("forker", join(fork_tid));
  writefd(fds[1], "k", 1);
  say("bystander", join(blocked_tid));
  say("side_effect", side_effect);
}

// Scenario single: a process without threads blocks and wakes in place.

static void scenario_single(void) {
  char buf[8] = {0};
  volatile int word = 0;
  check(pipe(fds) == 0, "pipe", 0);
  writefd(fds[1], "solo", 4);
  say("n", readfd(fds[0], buf, 7));
  put(buf);
  put("\n");
  sleep_ns(1 * MS);
  sched_yield();
  say("timeout", futex_wait(&word, 0, 1 * MS));
  say("self", thread_self() == getpid());
  say("join_self", thread_join(thread_self(), 0));
}

// Scenario inplace: a thread whose own wait ends first continues without a
// switch, although another thread exists.

static void scenario_inplace(void) {
  check(pipe(fds) == 0, "pipe", 0);
  spawn(block_read, 0);
  for (int i = 0; i < 20; i++) sleep_ns(MS / 2);
  put("inplace done\n");
  proc_exit(0);
}

// Scenario exec: a thread that is not the first replaces the program while
// the other threads run or block. Scenario exec-done is the replacement.

static int exec_thread(void *arg) {
  static char *args[] = {"threads", "exec-done", 0};
  thread_yield();
  put("exec\n");
  execv("/bin/threads", args);
  die("exec returned", 0);
}

static void scenario_exec_done(void) {
  check(thread_self() == getpid(), "exec tid", thread_self());
  check(join(spawn(quick, (void *)3)) == 3, "exec thread", 0);
  put("replaced\n");
}

// Scenario errno: each thread finds the errno of its own failed calls,
// whether the call fails at once or after it blocked.

struct timespec {
  i64 sec;
  u32 nsec;
};

static int errno_worker(void *arg) {
  int id = (int)(long)arg;
  volatile int slot = 0;
  thread_set_pointer((u32)&slot);

  // Fail at once, then let the other thread fail with another errno.
  int want = id ? EBADF : ENOENT;
  check((id ? dup(-1) : chdir("/no/such/dir")) == -1, "errno call", id);
  check(slot == want, "errno", slot);
  thread_yield();
  check(slot == want, "errno after yield", slot);

  // Fail after blocking, while the other thread runs.
  u64 set = USR1_SET;
  struct timespec ts = {0, (u32)((1 + id) * MS)};
  check(sigtimedwait(&set, 0, &ts) == -1, "sigtimedwait", id);
  return slot;
}

static void scenario_errno(void) {
  volatile int slot = 0;
  thread_set_pointer((u32)&slot);
  errno_per_thread = 1;

  // A lone thread's failed call reaches its errno.
  check(dup(-1) == -1, "dup", 0);
  say("lone", slot);
  slot = 0;

  // Two threads keep theirs apart, and leave the first thread's alone.
  int a = spawn(errno_worker, (void *)0), b = spawn(errno_worker, (void *)1);
  say("blocked0", join(a));
  say("blocked1", join(b));
  say("main", slot);
  check(chdir("/no/such/dir") == -1, "chdir", 0);
  say("after", slot);
}

// Scenario tls: each thread keeps its own thread-local storage base across
// switches, and a fork child that of the thread that forked.

static int tls_inherit(void *arg) {
  check(tls_get() == 111, "inherited tls", (int)tls_get());
  tls_set(222);
  thread_yield();
  check(tls_get() == 222, "tls after yield", (int)tls_get());
  sleep_ns(1 * MS);
  check(tls_get() == 222, "tls after sleep", (int)tls_get());

  // The child of a fork has this thread's base.
  int pid = fork();
  if (pid == 0) _exit(tls_get() == 222 ? 42 : 1);
  int status = 0;
  check(waitpid(pid, &status, 0) == pid, "waitpid", pid);
  check(tls_get() == 222, "tls after fork", (int)tls_get());
  return status >> 8;
}

static int tls_own(void *arg) {
  check(tls_get() == 333, "own tls", (int)tls_get());
  thread_yield();
  sleep_ns(2 * MS);
  check(tls_get() == 333, "own tls after sleep", (int)tls_get());
  return (int)tls_get();
}

static void scenario_tls(void) {
  tls_set(111);
  int a = spawn(tls_inherit, 0);
  int b = thread_create(tls_own, 0, 0, 0, 333);
  check(b > 0, "thread_create", b);
  thread_yield();
  check(tls_get() == 111, "main tls after yield", (int)tls_get());
  say("child", join(a));
  say("own", join(b));
  say("main", (int)tls_get());
}

// Scenario errors: the errors of join, detach and the futex calls, each of
// which leaves the threads and the waiters as they were.

static volatile int gate, joined_first;
static int victim;

static int gated(void *arg) {
  while (gate == 0) futex_wait(&gate, 0, -1);
  return 61;
}

static int first_joiner(void *arg) {
  joined_first = join(victim);
  return 0;
}

static void scenario_errors(void) {
  // A thread being joined takes no second join and no detach.
  victim = spawn(gated, 0);
  int joiner = spawn(first_joiner, 0);
  thread_yield();
  say("join_twice", thread_join(victim, 0));
  say("detach_joining", thread_detach(victim));
  gate = 1;
  futex_wake(&gate, 1);
  join(joiner);
  say("joined_first", joined_first);
  say("join_collected", thread_join(victim, 0));

  // A join with a bad result pointer leaves the thread to join again.
  int tid = spawn(quick, (void *)8);
  say("join_fault", thread_join(tid, (int *)0xfffffff0));
  say("join_again", join(tid));

  // Detaching a thread that has exited releases it.
  tid = spawn(quick, 0);
  for (int i = 0; i < 3; i++) thread_yield();
  say("detach_exited", thread_detach(tid));
  say("join_released", thread_join(tid, 0));

  // A futex word is an aligned word of the guest's memory.
  volatile int word = 0;
  say("wait_unaligned", futex_wait((volatile int *)((char *)&word + 1), 0, -1));
  say("wake_unaligned", futex_wake((volatile int *)((char *)&word + 1), 1));
  say("wait_fault", futex_wait((volatile int *)0xfffffff0, 0, -1));
}

// Scenario signal: a caught signal interrupts one thread that does not block
// it, which runs the handler, and leaves the other blocked threads waiting.

static volatile int handled, handler_tid;
static volatile int sig_words[3];

static void on_usr1(int sig) {
  handled++;
  handler_tid = thread_self();
}

static int usr1_blocked(void) {
  u64 old = 0;
  check(sigprocmask(SIG_BLOCK, 0, &old) == 0, "sigprocmask", 0);
  return (old & USR1_SET) != 0;
}

// sig_waiter waits on its word, blocking the signal first when it is thread
// 0. It returns the wait's result, less 100 when its mask changed meanwhile.
static int sig_waiter(void *arg) {
  int i = (int)(long)arg;
  u64 set = USR1_SET;
  if (i == 0) check(sigprocmask(SIG_BLOCK, &set, 0) == 0, "block", 0);
  int err = futex_wait(&sig_words[i], 0, -1);
  if (usr1_blocked() != (i == 0)) return err - 100;
  return err;
}

static void scenario_signal(void) {
  u64 act[2] = {(u32)(long)on_usr1, 0}, set = USR1_SET;
  int tids[3];
  check(sigaction(SIGUSR1, act, 0) == 0, "sigaction", 0);
  for (int i = 0; i < 3; i++) tids[i] = spawn(sig_waiter, (void *)(long)i);
  thread_yield();

  // Block the signal here, so that a thread that waits takes it.
  check(sigprocmask(SIG_BLOCK, &set, 0) == 0, "block", 0);
  check(kill(getpid(), SIGUSR1) == 0, "kill", 0);
  say("handled_here", handled);
  say("interrupted", join(tids[1]));
  say("handled", handled);
  say("by_waiter", handler_tid == tids[1]);
  say("wake_interrupted", futex_wake(&sig_words[1], 1));

  // The others still wait, with the masks they set.
  for (int i = 0; i < 3; i += 2) {
    sig_words[i] = 1;
    say("wake", futex_wake(&sig_words[i], 1));
    say("woken", join(tids[i]));
  }
  say("handled_once", handled);
  say("blocked_here", usr1_blocked());
}

// Scenario plain: a guest that cannot have a second thread is told so, and
// its only thread's exit ends the process as a return from main does.

static void scenario_plain(void) {
  say("create", thread_create(quick, 0, 0, 0, 0));
  say("create_tls", thread_create(quick, 0, 0, 0, 64));
  put("exiting\n");
  thread_exit(5);
}

void _start(void) {
  static char *argv[8];
  static char argbuf[256];
  u32 argc = 0, size = 0;
  args_sizes_get(&argc, &size);
  check(argc >= 2 && argc <= 8 && size <= sizeof argbuf, "args", (int)argc);
  args_get(argv, argbuf);
  const char *name = argv[1];

  if (seq(name, "join")) {
    scenario_join();
  } else if (seq(name, "read")) {
    scenario_read();
  } else if (seq(name, "poll")) {
    scenario_poll();
  } else if (seq(name, "futex")) {
    scenario_futex();
  } else if (seq(name, "many")) {
    scenario_many();
  } else if (seq(name, "exit")) {
    spawn_blocked();
    put("exiting\n");
    proc_exit(7);
  } else if (seq(name, "hang")) {
    spawn_blocked();
    put("blocked\n");
    block_read(0);
  } else if (seq(name, "exit-thread")) {
    spawn_blocked();
    spawn(exit_from_thread, 0);
    block_read(0);
  } else if (seq(name, "return")) {
    spawn_blocked();
    put("returning\n");
    return;
  } else if (seq(name, "main-exit")) {
    spawn(last_thread, 0);
    put("main thread exits\n");
    thread_exit(0);
  } else if (seq(name, "fork")) {
    scenario_fork();
  } else if (seq(name, "single")) {
    scenario_single();
  } else if (seq(name, "inplace")) {
    scenario_inplace();
  } else if (seq(name, "exec")) {
    spawn_blocked();
    spawn(exec_thread, 0);
    block_read(0);
  } else if (seq(name, "exec-done")) {
    scenario_exec_done();
  } else if (seq(name, "errno")) {
    scenario_errno();
  } else if (seq(name, "tls")) {
    scenario_tls();
  } else if (seq(name, "errors")) {
    scenario_errors();
  } else if (seq(name, "signal")) {
    scenario_signal();
  } else if (seq(name, "plain")) {
    scenario_plain();
  } else {
    die("unknown scenario", 0);
  }
  put("done\n");
}
