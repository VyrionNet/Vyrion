/* Runs scrypt.cl on the CPU (compiled by clang's OpenCL front end) so the
 * kernel's math can be checked without a GPU. Used by kernel_native_test.go. */
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static size_t g_id, g_size;
size_t ocl_gid(unsigned d) __asm__("_Z13get_global_idj");
size_t ocl_gid(unsigned d) { return g_id; }
size_t ocl_gsize(unsigned d) __asm__("_Z15get_global_sizej");
size_t ocl_gsize(unsigned d) { return g_size; }
unsigned ocl_rot(unsigned x, unsigned n) __asm__("_Z6rotatejj");
unsigned ocl_rot(unsigned x, unsigned n) { n &= 31; return n ? (x << n) | (x >> (32 - n)) : x; }
unsigned ocl_bsel(unsigned a, unsigned b, unsigned c) __asm__("_Z9bitselectjjj");
unsigned ocl_bsel(unsigned a, unsigned b, unsigned c) { return (a & ~c) | (b & c); }
unsigned ocl_inc(volatile unsigned *p) __asm__("_Z10atomic_incPU8CLglobalVj");
unsigned ocl_inc(volatile unsigned *p) { return (*p)++; }
unsigned ocl_min(volatile unsigned *p, unsigned v) __asm__("_Z10atomic_minPU8CLglobalVjj");
unsigned ocl_min(volatile unsigned *p, unsigned v) { unsigned o = *p; if (v < o) *p = v; return o; }

void hashes(const uint32_t *hdr, const uint32_t *mid, uint32_t base, void *V, uint32_t *out);
void search(const uint32_t *hdr, const uint32_t *mid, uint32_t base, uint32_t thi, uint32_t tlo, void *V,
            volatile uint32_t *res, volatile uint32_t *best);

/* args: mode(h|s) base count thi tlo, then 20 header words + 8 midstate words (hex) on stdin */
int main(int argc, char **argv) {
  uint32_t hdr[20], mid[8];
  for (int i = 0; i < 20; i++) if (scanf("%x", &hdr[i]) != 1) return 2;
  for (int i = 0; i < 8; i++) if (scanf("%x", &mid[i]) != 1) return 2;
  uint32_t base = strtoul(argv[2], 0, 0), n = strtoul(argv[3], 0, 0);
  g_size = n;
  void *V = calloc((size_t)n * 1024 * 128, 1);
  if (argv[1][0] == 'h') {
    uint32_t *out = calloc((size_t)n * 8, 4);
    for (g_id = 0; g_id < n; g_id++) hashes(hdr, mid, base, V, out);
    for (uint32_t i = 0; i < n; i++) {
      for (int k = 0; k < 8; k++) printf("%08x", out[i * 8 + k]);
      printf("\n");
    }
  } else {
    uint32_t res[256] = {0}, best[2] = {0xffffffffu, 0};
    uint32_t thi = strtoul(argv[4], 0, 0), tlo = strtoul(argv[5], 0, 0);
    for (g_id = 0; g_id < n; g_id++) search(hdr, mid, base, thi, tlo, V, res, best);
    printf("%u", res[0]);
    for (uint32_t i = 0; i < res[0] && i < 255; i++) printf(" %u", res[1 + i]);
    printf("\nbest %u %u\n", best[0], best[1]);
  }
  return 0;
}
