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
#define EDEADLK 16
#define EINVAL 28
#define ESRCH 71
#define ETIMEDOUT 73

#define MS 1000000LL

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
  int tid = spawn(quick, 0);
  say("detach", thread_detach(tid));
  say("join_detached", thread_join(tid, 0));
  say("detach_twice", thread_detach(tid));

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
static volatile int woken;

static int pipe_waiter(void *arg) {
  int i = (int)(long)arg;
  char c = 0;
  check(readfd(many_fds[i][0], &c, 1) == 1, "many read", i);
  woken++;
  return c;
}

static int futex_waiter(void *arg) {
  int i = (int)(long)arg;
  while (many_words[i] == 0) futex_wait(&many_words[i], 0, -1);
  woken++;
  return many_words[i];
}

static int sleeper(void *arg) {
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

  // Let every thread block, then wake them last to first.
  sleep_ns(20 * MS);
  say("slept", woken);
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
  } else {
    die("unknown scenario", 0);
  }
  put("done\n");
}
