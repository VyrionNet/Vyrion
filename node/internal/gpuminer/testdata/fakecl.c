/* A stand-in OpenCL runtime for tests on machines without a GPU.
 *
 * Implements the OpenCL calls the Vyrion miner uses. clBuildProgram compiles
 * the kernel source with clang's real OpenCL C front end (honouring the build
 * options) into a shared object that runs on the CPU; kernels execute over
 * the global range on two threads. Reports one "GPU" device.
 *
 *   clang -shared -fPIC -O2 -o libfakecl.so fakecl.c -ldl -lpthread
 *   VYRION_OPENCL=$PWD/libfakecl.so FAKECL_CLANG=clang go test ./internal/gpuminer
 */
#define _GNU_SOURCE
#include <dlfcn.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

typedef int32_t cl_int;
typedef uint32_t cl_uint;
typedef uint64_t cl_ulong;

#define MAXMEM 4096
typedef struct { void *p; size_t n; } mem_t;
static mem_t *mems[MAXMEM];
static pthread_mutex_t mu = PTHREAD_MUTEX_INITIALIZER;

typedef struct { char *src; void *so; char log[8192]; } prog_t;
typedef struct { prog_t *prog; void *fn; uintptr_t args[16]; } kern_t;

static const char *BUILTINS =
  "#include <stddef.h>\n#include <stdint.h>\n"
  "static __thread size_t g_id, g_size;\n"
  "size_t ocl_gid(unsigned d) __asm__(\"_Z13get_global_idj\"); size_t ocl_gid(unsigned d){return g_id;}\n"
  "size_t ocl_gsize(unsigned d) __asm__(\"_Z15get_global_sizej\"); size_t ocl_gsize(unsigned d){return g_size;}\n"
  "unsigned ocl_rot(unsigned x, unsigned n) __asm__(\"_Z6rotatejj\"); unsigned ocl_rot(unsigned x, unsigned n){n&=31;return n?(x<<n)|(x>>(32-n)):x;}\n"
  "unsigned ocl_bsel(unsigned a, unsigned b, unsigned c) __asm__(\"_Z9bitselectjjj\"); unsigned ocl_bsel(unsigned a, unsigned b, unsigned c){return (a&~c)|(b&c);}\n"
  "unsigned ocl_inc(volatile unsigned *p) __asm__(\"_Z10atomic_incPU8CLglobalVj\"); unsigned ocl_inc(volatile unsigned *p){return __atomic_fetch_add(p,1,__ATOMIC_SEQ_CST);}\n"
  "unsigned ocl_min(volatile unsigned *p, unsigned v) __asm__(\"_Z10atomic_minPU8CLglobalVjj\");\n"
  "unsigned ocl_min(volatile unsigned *p, unsigned v){unsigned o=__atomic_load_n(p,__ATOMIC_SEQ_CST);while(v<o&&!__atomic_compare_exchange_n(p,&o,v,0,__ATOMIC_SEQ_CST,__ATOMIC_SEQ_CST)){}return o;}\n"
  "typedef void (*kfn)(uintptr_t,uintptr_t,uintptr_t,uintptr_t,uintptr_t,uintptr_t,uintptr_t,uintptr_t);\n"
  "void fake_run(void *fn, const uintptr_t *a, size_t start, size_t end, size_t size){g_size=size;for(g_id=start;g_id<end;g_id++)((kfn)fn)(a[0],a[1],a[2],a[3],a[4],a[5],a[6],a[7]);}\n";

cl_int clGetPlatformIDs(cl_uint n, void **p, cl_uint *num) { if (num) *num = 1; if (p && n) p[0] = (void *)0x1; return 0; }

static cl_int put(const void *v, size_t len, size_t size, void *val, size_t *ret) {
  if (ret) *ret = len;
  if (val) { if (size < len) return -30; memcpy(val, v, len); }
  return 0;
}
static cl_int putstr(const char *s, size_t size, void *val, size_t *ret) { return put(s, strlen(s) + 1, size, val, ret); }

cl_int clGetPlatformInfo(void *p, cl_uint param, size_t size, void *val, size_t *ret) {
  return putstr(param == 0x0901 ? "OpenCL 1.2 FakeCL" : "FakeCL (CPU stand-in)", size, val, ret);
}
cl_int clGetDeviceIDs(void *p, cl_ulong type, cl_uint n, void **d, cl_uint *num) {
  if (!(type & 4)) { if (num) *num = 0; return -1; }
  if (num) *num = 1;
  if (d && n) d[0] = (void *)0x2;
  return 0;
}
cl_int clGetDeviceInfo(void *d, cl_uint param, size_t size, void *val, size_t *ret) {
  cl_ulong u64; cl_uint u32; size_t sz;
  switch (param) {
  case 0x1000: u64 = 4; return put(&u64, 8, size, val, ret);              /* GPU */
  case 0x1002: u32 = 2; return put(&u32, 4, size, val, ret);              /* compute units */
  case 0x1004: sz = 256; return put(&sz, sizeof sz, size, val, ret);      /* work group */
  case 0x100C: u32 = 1000; return put(&u32, 4, size, val, ret);
  case 0x1010: u64 = 64ull << 20; return put(&u64, 8, size, val, ret);   /* max alloc */
  case 0x101F: u64 = 128ull << 20; return put(&u64, 8, size, val, ret);  /* global mem */
  case 0x102B: return putstr("FakeCL Test GPU", size, val, ret);
  case 0x102C: return putstr("Vyrion tests", size, val, ret);
  case 0x102D: return putstr("1.0", size, val, ret);
  default: return putstr("", size, val, ret);
  }
}
void *clCreateContext(const intptr_t *props, cl_uint n, void **d, void *cb, void *ud, cl_int *err) { if (err) *err = 0; return (void *)0x3; }
void *clCreateCommandQueue(void *c, void *d, cl_ulong props, cl_int *err) { if (err) *err = 0; return (void *)0x4; }

void *clCreateProgramWithSource(void *c, cl_uint n, const char **s, const size_t *len, cl_int *err) {
  prog_t *p = calloc(1, sizeof *p);
  p->src = strdup(s[0]);
  if (err) *err = 0;
  return p;
}

cl_int clBuildProgram(prog_t *p, cl_uint n, void **d, const char *opts, void *cb, void *ud) {
  char dir[] = "/tmp/fakeclXXXXXX";
  if (!mkdtemp(dir)) return -11;
  char kf[256], bf[256], so[256], cmd[4096], lf[256];
  snprintf(kf, sizeof kf, "%s/k.cl", dir); snprintf(bf, sizeof bf, "%s/b.c", dir);
  snprintf(so, sizeof so, "%s/k.so", dir); snprintf(lf, sizeof lf, "%s/log", dir);
  FILE *f = fopen(kf, "w"); fputs(p->src, f); fclose(f);
  f = fopen(bf, "w"); fputs(BUILTINS, f); fclose(f);
  const char *clang = getenv("FAKECL_CLANG"); if (!clang) clang = "clang";
  snprintf(cmd, sizeof cmd,
    "%s -x cl -cl-std=CL1.2 -Xclang -finclude-default-header -target x86_64-unknown-linux-gnu -O2 -fPIC %s -c -o %s/k.o %s > %s 2>&1 && "
    "%s -O2 -fPIC -c -o %s/b.o %s >> %s 2>&1 && %s -shared -o %s %s/k.o %s/b.o >> %s 2>&1",
    clang, opts ? opts : "", dir, kf, lf, clang, dir, bf, lf, clang, so, dir, dir, lf);
  int rc = system(cmd);
  f = fopen(lf, "r"); if (f) { size_t r = fread(p->log, 1, sizeof p->log - 1, f); p->log[r] = 0; fclose(f); }
  if (rc != 0) return -11;
  p->so = dlopen(so, RTLD_NOW | RTLD_LOCAL);
  return p->so ? 0 : -11;
}
cl_int clGetProgramBuildInfo(prog_t *p, void *d, cl_uint param, size_t size, void *val, size_t *ret) { return putstr(p->log, size, val, ret); }

void *clCreateKernel(prog_t *p, const char *name, cl_int *err) {
  void *fn = p->so ? dlsym(p->so, name) : 0;
  if (!fn) { if (err) *err = -46; return 0; }
  kern_t *k = calloc(1, sizeof *k);
  k->prog = p; k->fn = fn;
  if (err) *err = 0;
  return k;
}
cl_int clGetKernelWorkGroupInfo(void *k, void *d, cl_uint param, size_t size, void *val, size_t *ret) {
  size_t v = param == 0x11B3 ? 32 : 256;
  return put(&v, sizeof v, size, val, ret);
}

void *clCreateBuffer(void *c, cl_ulong flags, size_t size, void *host, cl_int *err) {
  mem_t *m = calloc(1, sizeof *m);
  m->p = calloc(1, size); m->n = size;
  if (!m->p) { free(m); if (err) *err = -4; return 0; }
  pthread_mutex_lock(&mu);
  for (int i = 0; i < MAXMEM; i++) if (!mems[i]) { mems[i] = m; break; }
  pthread_mutex_unlock(&mu);
  if (err) *err = 0;
  return m;
}
static mem_t *asmem(void *h) {
  for (int i = 0; i < MAXMEM; i++) if (mems[i] && mems[i] == h) return mems[i];
  return 0;
}
cl_int clSetKernelArg(kern_t *k, cl_uint i, size_t size, const void *v) {
  if (i >= 16) return -49;
  if (size == sizeof(void *)) {
    mem_t *m = asmem(*(void *const *)v);
    if (m) { k->args[i] = (uintptr_t)m->p; return 0; }
  }
  if (size == 4) { k->args[i] = *(const uint32_t *)v; return 0; }
  return -51;
}
cl_int clEnqueueWriteBuffer(void *q, mem_t *m, cl_uint blk, size_t off, size_t cb, const void *ptr, cl_uint ne, void *w, void *e) {
  if (!asmem(m) || off + cb > m->n) return -30;
  memcpy((char *)m->p + off, ptr, cb);
  return 0;
}
cl_int clEnqueueReadBuffer(void *q, mem_t *m, cl_uint blk, size_t off, size_t cb, void *ptr, cl_uint ne, void *w, void *e) {
  if (!asmem(m) || off + cb > m->n) return -30;
  memcpy(ptr, (char *)m->p + off, cb);
  return 0;
}

typedef void (*runfn)(void *, const uintptr_t *, size_t, size_t, size_t);
typedef struct { runfn run; kern_t *k; size_t a, b, n; } job_t;
static void *worker(void *x) { job_t *j = x; j->run(j->k->fn, j->k->args, j->a, j->b, j->n); return 0; }

cl_int clEnqueueNDRangeKernel(void *q, kern_t *k, cl_uint dim, const size_t *off, const size_t *global, const size_t *local, cl_uint ne, void *w, void *e) {
  if (!k || dim != 1 || !global) return -30;
  size_t n = global[0];
  if (local && local[0] && n % local[0]) return -54; /* like real drivers in OpenCL 1.2 */
  runfn run = (runfn)dlsym(k->prog->so, "fake_run");
  job_t j[2] = {{run, k, 0, n / 2, n}, {run, k, n / 2, n, n}};
  pthread_t t;
  pthread_create(&t, 0, worker, &j[1]);
  worker(&j[0]);
  pthread_join(t, 0);
  return 0;
}
cl_int clFinish(void *q) { return 0; }
cl_int clReleaseMemObject(mem_t *m) {
  pthread_mutex_lock(&mu);
  for (int i = 0; i < MAXMEM; i++) if (mems[i] == m) mems[i] = 0;
  pthread_mutex_unlock(&mu);
  if (m) { free(m->p); free(m); }
  return 0;
}
cl_int clReleaseKernel(kern_t *k) { free(k); return 0; }
cl_int clReleaseProgram(prog_t *p) { if (p) { free(p->src); free(p); } return 0; }
cl_int clReleaseCommandQueue(void *q) { return 0; }
cl_int clReleaseContext(void *c) { return 0; }
