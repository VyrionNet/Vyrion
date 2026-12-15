/* Vyrion GPU miner kernel: scrypt(header, header, N=1024, r=1, p=1, 32) over an
 * 80-byte block header, i.e. Vyrion's (and Litecoin's) proof of work.
 *
 * Original implementation for Vyrion, written from RFC 7914 (scrypt), RFC 2104
 * (HMAC) and FIPS 180-4 (SHA-256). One work-item computes one hash.
 *
 * Build options (set by the host after auto-tuning):
 *   -D LOOKUP_GAP=g   keep every g-th scratchpad entry and recompute the rest
 *                     (memory per hash = 128 KiB / g; trades memory for compute)
 *   -D MAX_OUT=n      result slots per batch
 *
 * Scratchpad layout is interleaved by work-item ((entry * threads + gid) * 8
 * uint4), so neighbouring work-items touch neighbouring memory.
 */
#ifndef LOOKUP_GAP
#define LOOKUP_GAP 1
#endif
#ifndef MAX_OUT
#define MAX_OUT 255
#endif
#define SCRYPT_N 1024U
#define V_ENTRIES ((SCRYPT_N + LOOKUP_GAP - 1) / LOOKUP_GAP)

__constant uint K256[64] = {
  0x428a2f98U, 0x71374491U, 0xb5c0fbcfU, 0xe9b5dba5U, 0x3956c25bU, 0x59f111f1U, 0x923f82a4U, 0xab1c5ed5U,
  0xd807aa98U, 0x12835b01U, 0x243185beU, 0x550c7dc3U, 0x72be5d74U, 0x80deb1feU, 0x9bdc06a7U, 0xc19bf174U,
  0xe49b69c1U, 0xefbe4786U, 0x0fc19dc6U, 0x240ca1ccU, 0x2de92c6fU, 0x4a7484aaU, 0x5cb0a9dcU, 0x76f988daU,
  0x983e5152U, 0xa831c66dU, 0xb00327c8U, 0xbf597fc7U, 0xc6e00bf3U, 0xd5a79147U, 0x06ca6351U, 0x14292967U,
  0x27b70a85U, 0x2e1b2138U, 0x4d2c6dfcU, 0x53380d13U, 0x650a7354U, 0x766a0abbU, 0x81c2c92eU, 0x92722c85U,
  0xa2bfe8a1U, 0xa81a664bU, 0xc24b8b70U, 0xc76c51a3U, 0xd192e819U, 0xd6990624U, 0xf40e3585U, 0x106aa070U,
  0x19a4c116U, 0x1e376c08U, 0x2748774cU, 0x34b0bcb5U, 0x391c0cb3U, 0x4ed8aa4aU, 0x5b9cca4fU, 0x682e6ff3U,
  0x748f82eeU, 0x78a5636fU, 0x84c87814U, 0x8cc70208U, 0x90befffaU, 0xa4506cebU, 0xbef9a3f7U, 0xc67178f2U
};

#define ROTL(x, n) rotate((uint)(x), (uint)(n))
#define S0(x) (ROTL(x, 30U) ^ ROTL(x, 19U) ^ ROTL(x, 10U))
#define S1(x) (ROTL(x, 26U) ^ ROTL(x, 21U) ^ ROTL(x, 7U))
#define s0(x) (ROTL(x, 25U) ^ ROTL(x, 14U) ^ ((x) >> 3))
#define s1(x) (ROTL(x, 15U) ^ ROTL(x, 13U) ^ ((x) >> 10))
#define CH(x, y, z) bitselect((z), (y), (x))
#define MAJ(x, y, z) bitselect((x), (y), (x) ^ (z))

uint bswap32(uint x) {
  return ROTL(x & 0x00FF00FFU, 24U) | ROTL(x & 0xFF00FF00U, 8U);
}

void sha256_init(uint *s) {
  s[0] = 0x6a09e667U; s[1] = 0xbb67ae85U; s[2] = 0x3c6ef372U; s[3] = 0xa54ff53aU;
  s[4] = 0x510e527fU; s[5] = 0x9b05688cU; s[6] = 0x1f83d9abU; s[7] = 0x5be0cd19U;
}

/* One SHA-256 compression of the 16 big-endian words in w into state s. */
void sha256_block(uint *s, const uint *in) {
  uint w[16];
#pragma unroll
  for (int i = 0; i < 16; i++) w[i] = in[i];
  uint a = s[0], b = s[1], c = s[2], d = s[3], e = s[4], f = s[5], g = s[6], h = s[7];
#pragma unroll
  for (int i = 0; i < 64; i++) {
    uint wi;
    if (i < 16) {
      wi = w[i];
    } else {
      wi = s1(w[(i - 2) & 15]) + w[(i - 7) & 15] + s0(w[(i - 15) & 15]) + w[i & 15];
      w[i & 15] = wi;
    }
    uint t1 = h + S1(e) + CH(e, f, g) + K256[i] + wi;
    uint t2 = S0(a) + MAJ(a, b, c);
    h = g; g = f; f = e; e = d + t1; d = c; c = b; b = a; a = t1 + t2;
  }
  s[0] += a; s[1] += b; s[2] += c; s[3] += d; s[4] += e; s[5] += f; s[6] += g; s[7] += h;
}

/* Salsa20/8 core with feed-forward, in place on 16 words. */
#define QR(a, b, c, d) \
  b ^= ROTL(a + d, 7U); c ^= ROTL(b + a, 9U); d ^= ROTL(c + b, 13U); a ^= ROTL(d + c, 18U);
void salsa8(uint *B) {
  uint x0 = B[0], x1 = B[1], x2 = B[2], x3 = B[3], x4 = B[4], x5 = B[5], x6 = B[6], x7 = B[7];
  uint x8 = B[8], x9 = B[9], x10 = B[10], x11 = B[11], x12 = B[12], x13 = B[13], x14 = B[14], x15 = B[15];
#pragma unroll
  for (int i = 0; i < 4; i++) {
    QR(x0, x4, x8, x12) QR(x5, x9, x13, x1) QR(x10, x14, x2, x6) QR(x15, x3, x7, x11)
    QR(x0, x1, x2, x3) QR(x5, x6, x7, x4) QR(x10, x11, x8, x9) QR(x15, x12, x13, x14)
  }
  B[0] += x0; B[1] += x1; B[2] += x2; B[3] += x3; B[4] += x4; B[5] += x5; B[6] += x6; B[7] += x7;
  B[8] += x8; B[9] += x9; B[10] += x10; B[11] += x11; B[12] += x12; B[13] += x13; B[14] += x14; B[15] += x15;
}

/* scrypt BlockMix with r = 1. */
void blockmix(uint *X) {
#pragma unroll
  for (int i = 0; i < 16; i++) X[i] ^= X[16 + i];
  salsa8(X);
#pragma unroll
  for (int i = 0; i < 16; i++) X[16 + i] ^= X[i];
  salsa8(X + 16);
}

void v_store(__global uint4 *V, size_t idx, const uint *X) {
#pragma unroll
  for (int k = 0; k < 8; k++)
    V[idx + k] = (uint4)(X[4 * k], X[4 * k + 1], X[4 * k + 2], X[4 * k + 3]);
}
void v_load(__global const uint4 *V, size_t idx, uint *Y) {
#pragma unroll
  for (int k = 0; k < 8; k++) {
    uint4 v = V[idx + k];
    Y[4 * k] = v.x; Y[4 * k + 1] = v.y; Y[4 * k + 2] = v.z; Y[4 * k + 3] = v.w;
  }
}

/* Full scrypt for one nonce. hdr: 20 big-endian header words (word 19 is
 * replaced by the nonce); mid: SHA-256 state after the first 64 header bytes.
 * Writes the 8 big-endian hash words to out. */
void scrypt_hash(__global const uint *hdr, __global const uint *mid, uint nonce,
                        __global uint4 *V, size_t gid, size_t threads, uint *out) {
  uint t[16], s[8], ist[8], ost[8], X[32];
  const uint nbe = bswap32(nonce);

  /* HMAC key: the 80-byte header is longer than a block, so K = SHA256(header). */
#pragma unroll
  for (int i = 0; i < 8; i++) s[i] = mid[i];
  t[0] = hdr[16]; t[1] = hdr[17]; t[2] = hdr[18]; t[3] = nbe; t[4] = 0x80000000U;
#pragma unroll
  for (int i = 5; i < 15; i++) t[i] = 0;
  t[15] = 640;
  sha256_block(s, t);

  /* Inner and outer HMAC states. */
#pragma unroll
  for (int i = 0; i < 8; i++) t[i] = s[i] ^ 0x36363636U;
#pragma unroll
  for (int i = 8; i < 16; i++) t[i] = 0x36363636U;
  sha256_init(ist);
  sha256_block(ist, t);
#pragma unroll
  for (int i = 0; i < 8; i++) t[i] = s[i] ^ 0x5c5c5c5cU;
#pragma unroll
  for (int i = 8; i < 16; i++) t[i] = 0x5c5c5c5cU;
  sha256_init(ost);
  sha256_block(ost, t);

  /* PBKDF2(P = header, S = header, c = 1, 128 bytes) -> X. */
  uint ist0[8];
#pragma unroll
  for (int i = 0; i < 8; i++) ist0[i] = ist[i];
#pragma unroll
  for (int i = 0; i < 16; i++) t[i] = hdr[i];
  sha256_block(ist0, t);
#pragma unroll
  for (uint blk = 1; blk <= 4; blk++) {
#pragma unroll
    for (int i = 0; i < 8; i++) s[i] = ist0[i];
    t[0] = hdr[16]; t[1] = hdr[17]; t[2] = hdr[18]; t[3] = nbe; t[4] = blk; t[5] = 0x80000000U;
#pragma unroll
    for (int i = 6; i < 15; i++) t[i] = 0;
    t[15] = (64 + 84) * 8;
    sha256_block(s, t);
#pragma unroll
    for (int i = 0; i < 8; i++) t[i] = s[i];
    t[8] = 0x80000000U;
#pragma unroll
    for (int i = 9; i < 15; i++) t[i] = 0;
    t[15] = (64 + 32) * 8;
#pragma unroll
    for (int i = 0; i < 8; i++) s[i] = ost[i];
    sha256_block(s, t);
#pragma unroll
    for (int i = 0; i < 8; i++) X[(blk - 1) * 8 + i] = bswap32(s[i]);
  }

  /* ROMix. */
  for (uint i = 0; i < SCRYPT_N; i++) {
#if LOOKUP_GAP > 1
    if (i % LOOKUP_GAP == 0)
#endif
      v_store(V, ((size_t)(i / LOOKUP_GAP) * threads + gid) * 8, X);
    blockmix(X);
  }
  for (uint i = 0; i < SCRYPT_N; i++) {
    uint j = X[16] & (SCRYPT_N - 1);
    uint Y[32];
    v_load(V, ((size_t)(j / LOOKUP_GAP) * threads + gid) * 8, Y);
#if LOOKUP_GAP > 1
    for (uint k = j % LOOKUP_GAP; k > 0; k--) blockmix(Y);
#endif
#pragma unroll
    for (int k = 0; k < 32; k++) X[k] ^= Y[k];
    blockmix(X);
  }

  /* PBKDF2(P = header, S = X, c = 1, 32 bytes). */
#pragma unroll
  for (int i = 0; i < 8; i++) s[i] = ist[i];
#pragma unroll
  for (int i = 0; i < 16; i++) t[i] = bswap32(X[i]);
  sha256_block(s, t);
#pragma unroll
  for (int i = 0; i < 16; i++) t[i] = bswap32(X[16 + i]);
  sha256_block(s, t);
  t[0] = 1; t[1] = 0x80000000U;
#pragma unroll
  for (int i = 2; i < 15; i++) t[i] = 0;
  t[15] = (64 + 128 + 4) * 8;
  sha256_block(s, t);
#pragma unroll
  for (int i = 0; i < 8; i++) t[i] = s[i];
  t[8] = 0x80000000U;
#pragma unroll
  for (int i = 9; i < 15; i++) t[i] = 0;
  t[15] = (64 + 32) * 8;
#pragma unroll
  for (int i = 0; i < 8; i++) out[i] = ost[i];
  sha256_block(out, t);
}

/* Mining: report nonces whose hash (a little-endian 256-bit number) has its
 * top 64 bits <= (thi:tlo). The host re-checks every result on the CPU.
 * res[0] = result count, res[1..MAX_OUT] = nonces.
 * best[0] = smallest top word seen this batch, best[1] = its nonce (display). */
__kernel void search(__global const uint *hdr, __global const uint *mid, uint base,
                     uint thi, uint tlo, __global uint4 *V,
                     __global volatile uint *res, __global volatile uint *best) {
  const size_t gid = get_global_id(0);
  const uint nonce = base + (uint)gid;
  uint h[8];
  scrypt_hash(hdr, mid, nonce, V, gid, get_global_size(0), h);
  const uint hi = bswap32(h[7]), lo = bswap32(h[6]);
  if (hi < thi || (hi == thi && lo <= tlo)) {
    uint slot = atomic_inc(&res[0]);
    if (slot < MAX_OUT) res[1 + slot] = nonce;
  }
  if (hi <= best[0]) {
    uint old = atomic_min(&best[0], hi);
    if (hi < old) best[1] = nonce;
  }
}

/* Self-test: write every hash (8 big-endian words per work-item). */
__kernel void hashes(__global const uint *hdr, __global const uint *mid, uint base,
                     __global uint4 *V, __global uint *out) {
  const size_t gid = get_global_id(0);
  uint h[8];
  scrypt_hash(hdr, mid, base + (uint)gid, V, gid, get_global_size(0), h);
#pragma unroll
  for (int i = 0; i < 8; i++) out[gid * 8 + i] = h[i];
}
