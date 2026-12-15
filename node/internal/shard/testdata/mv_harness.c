/* Runs matvec.cl on the CPU (compiled by clang's OpenCL front end) so the
 * kernels' math can be checked without a GPU. Used by gpu_native_test.go.
 * args: kernel W.bin x.bin y.bin cols rowBytes rows T */
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static size_t g_id;
size_t ocl_gid(unsigned d) __asm__("_Z13get_global_idj");
size_t ocl_gid(unsigned d) { return g_id; }

typedef void (*kfn)(const uint8_t *, const float *, float *, uint32_t, uint32_t, uint32_t, uint32_t);
void mv_q8_0(const uint8_t *, const float *, float *, uint32_t, uint32_t, uint32_t, uint32_t);
void mv_q4_0(const uint8_t *, const float *, float *, uint32_t, uint32_t, uint32_t, uint32_t);
void mv_q5_0(const uint8_t *, const float *, float *, uint32_t, uint32_t, uint32_t, uint32_t);
void mv_q4_k(const uint8_t *, const float *, float *, uint32_t, uint32_t, uint32_t, uint32_t);
void mv_q5_k(const uint8_t *, const float *, float *, uint32_t, uint32_t, uint32_t, uint32_t);
void mv_q6_k(const uint8_t *, const float *, float *, uint32_t, uint32_t, uint32_t, uint32_t);
void mv_f16(const uint8_t *, const float *, float *, uint32_t, uint32_t, uint32_t, uint32_t);

static void *slurp(const char *p, size_t *n) {
  FILE *f = fopen(p, "rb");
  if (!f) exit(3);
  fseek(f, 0, SEEK_END);
  *n = ftell(f);
  fseek(f, 0, SEEK_SET);
  void *b = malloc(*n + 1);
  if (fread(b, 1, *n, f) != *n) exit(4);
  fclose(f);
  return b;
}

int main(int argc, char **argv) {
  if (argc != 9) return 2;
  const char *k = argv[1];
  kfn f = !strcmp(k, "mv_q8_0") ? mv_q8_0 : !strcmp(k, "mv_q4_0") ? mv_q4_0 : !strcmp(k, "mv_q5_0") ? mv_q5_0 :
          !strcmp(k, "mv_q4_k") ? mv_q4_k : !strcmp(k, "mv_q5_k") ? mv_q5_k : !strcmp(k, "mv_q6_k") ? mv_q6_k :
          !strcmp(k, "mv_f16") ? mv_f16 : 0;
  if (!f) return 5;
  size_t nw, nx;
  uint8_t *W = slurp(argv[2], &nw);
  float *x = slurp(argv[3], &nx);
  uint32_t cols = atoi(argv[5]), rb = atoi(argv[6]), rows = atoi(argv[7]), T = atoi(argv[8]);
  float *y = calloc((size_t)rows * T, 4);
  for (g_id = 0; g_id < rows; g_id++) f(W, x, y, cols, rb, rows, T);
  FILE *o = fopen(argv[4], "wb");
  fwrite(y, 4, (size_t)rows * T, o);
  fclose(o);
  return 0;
}
