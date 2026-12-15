// Matrix-vector products for quantized weights (SIA pooled model).
// One work item computes one output row for up to T input vectors.
// Layouts: W row-major in its GGUF block format, x[t*cols + c], y[t*rows + r].

#define MAXT 8

inline float h2f(ushort h) {
  uint s = (uint)(h & 0x8000) << 16;
  uint e = (h >> 10) & 0x1f;
  uint m = h & 0x3ff;
  if (e == 0) {
    if (m == 0) return as_float(s);
    float f = (float)m * 5.9604644775390625e-08f; // 2^-24
    return (h & 0x8000) ? -f : f;
  }
  if (e == 31) return as_float(s | 0x7f800000 | (m << 13));
  return as_float(s | ((e + 112) << 23) | (m << 13));
}

inline float rdh(global const uchar *p) { return h2f((ushort)p[0] | ((ushort)p[1] << 8)); }

inline void scale_min_k4(int j, global const uchar *q, float *sc, float *mn) {
  if (j < 4) {
    *sc = (float)(q[j] & 63);
    *mn = (float)(q[j + 4] & 63);
  } else {
    *sc = (float)((q[j + 4] & 0x0f) | ((q[j - 4] >> 6) << 4));
    *mn = (float)((q[j + 4] >> 4) | ((q[j] >> 6) << 4));
  }
}

kernel void mv_q8_0(global const uchar *W, global const float *x, global float *y, uint cols, uint rowBytes, uint rows, uint T) {
  uint r = get_global_id(0);
  if (r >= rows) return;
  global const uchar *row = W + (size_t)r * rowBytes;
  float acc[MAXT];
  for (uint t = 0; t < T; t++) acc[t] = 0.0f;
  uint nb = cols / 32;
  for (uint b = 0; b < nb; b++) {
    global const uchar *blk = row + b * 34;
    float d = rdh(blk);
    for (uint t = 0; t < T; t++) {
      global const float *xv = x + t * cols + b * 32;
      float s = 0.0f;
      for (int j = 0; j < 32; j++) s += (float)((char)blk[2 + j]) * xv[j];
      acc[t] += d * s;
    }
  }
  for (uint t = 0; t < T; t++) y[t * rows + r] = acc[t];
}

kernel void mv_q4_0(global const uchar *W, global const float *x, global float *y, uint cols, uint rowBytes, uint rows, uint T) {
  uint r = get_global_id(0);
  if (r >= rows) return;
  global const uchar *row = W + (size_t)r * rowBytes;
  float acc[MAXT];
  for (uint t = 0; t < T; t++) acc[t] = 0.0f;
  uint nb = cols / 32;
  for (uint b = 0; b < nb; b++) {
    global const uchar *blk = row + b * 18;
    float d = rdh(blk);
    for (uint t = 0; t < T; t++) {
      global const float *xv = x + t * cols + b * 32;
      float s = 0.0f;
      for (int j = 0; j < 16; j++) {
        uchar q = blk[2 + j];
        s += (float)((int)(q & 0x0f) - 8) * xv[j] + (float)((int)(q >> 4) - 8) * xv[j + 16];
      }
      acc[t] += d * s;
    }
  }
  for (uint t = 0; t < T; t++) y[t * rows + r] = acc[t];
}

kernel void mv_q5_0(global const uchar *W, global const float *x, global float *y, uint cols, uint rowBytes, uint rows, uint T) {
  uint r = get_global_id(0);
  if (r >= rows) return;
  global const uchar *row = W + (size_t)r * rowBytes;
  float acc[MAXT];
  for (uint t = 0; t < T; t++) acc[t] = 0.0f;
  uint nb = cols / 32;
  for (uint b = 0; b < nb; b++) {
    global const uchar *blk = row + b * 22;
    float d = rdh(blk);
    uint qh = (uint)blk[2] | ((uint)blk[3] << 8) | ((uint)blk[4] << 16) | ((uint)blk[5] << 24);
    for (uint t = 0; t < T; t++) {
      global const float *xv = x + t * cols + b * 32;
      float s = 0.0f;
      for (int j = 0; j < 16; j++) {
        uchar q = blk[6 + j];
        int x0 = (int)((q & 0x0f) | (((qh >> j) << 4) & 0x10)) - 16;
        int x1 = (int)((q >> 4) | ((qh >> (j + 12)) & 0x10)) - 16;
        s += (float)x0 * xv[j] + (float)x1 * xv[j + 16];
      }
      acc[t] += d * s;
    }
  }
  for (uint t = 0; t < T; t++) y[t * rows + r] = acc[t];
}

kernel void mv_q4_k(global const uchar *W, global const float *x, global float *y, uint cols, uint rowBytes, uint rows, uint T) {
  uint r = get_global_id(0);
  if (r >= rows) return;
  global const uchar *row = W + (size_t)r * rowBytes;
  float acc[MAXT];
  for (uint t = 0; t < T; t++) acc[t] = 0.0f;
  uint nb = cols / 256;
  for (uint b = 0; b < nb; b++) {
    global const uchar *blk = row + b * 144;
    float d = rdh(blk), dmin = rdh(blk + 2);
    global const uchar *sc = blk + 4;
    for (int g = 0; g < 4; g++) {
      float s1, m1, s2, m2;
      scale_min_k4(2 * g, sc, &s1, &m1);
      scale_min_k4(2 * g + 1, sc, &s2, &m2);
      global const uchar *q = blk + 16 + 32 * g;
      uint base = b * 256 + g * 64;
      for (uint t = 0; t < T; t++) {
        global const float *xa = x + t * cols + base;
        float sa = 0.0f, sb = 0.0f, xa_s = 0.0f, xb_s = 0.0f;
        for (int l = 0; l < 32; l++) {
          float a = xa[l], c = xa[32 + l];
          sa += (float)(q[l] & 0x0f) * a;
          sb += (float)(q[l] >> 4) * c;
          xa_s += a;
          xb_s += c;
        }
        acc[t] += d * s1 * sa - dmin * m1 * xa_s + d * s2 * sb - dmin * m2 * xb_s;
      }
    }
  }
  for (uint t = 0; t < T; t++) y[t * rows + r] = acc[t];
}

kernel void mv_q5_k(global const uchar *W, global const float *x, global float *y, uint cols, uint rowBytes, uint rows, uint T) {
  uint r = get_global_id(0);
  if (r >= rows) return;
  global const uchar *row = W + (size_t)r * rowBytes;
  float acc[MAXT];
  for (uint t = 0; t < T; t++) acc[t] = 0.0f;
  uint nb = cols / 256;
  for (uint b = 0; b < nb; b++) {
    global const uchar *blk = row + b * 176;
    float d = rdh(blk), dmin = rdh(blk + 2);
    global const uchar *sc = blk + 4;
    global const uchar *qh = blk + 16;
    uchar u1 = 1, u2 = 2;
    for (int g = 0; g < 4; g++) {
      float s1, m1, s2, m2;
      scale_min_k4(2 * g, sc, &s1, &m1);
      scale_min_k4(2 * g + 1, sc, &s2, &m2);
      global const uchar *ql = blk + 48 + 32 * g;
      uint base = b * 256 + g * 64;
      for (uint t = 0; t < T; t++) {
        global const float *xa = x + t * cols + base;
        float sa = 0.0f, sb = 0.0f, xa_s = 0.0f, xb_s = 0.0f;
        for (int l = 0; l < 32; l++) {
          float a = xa[l], c = xa[32 + l];
          float v1 = (float)((ql[l] & 0x0f) + ((qh[l] & u1) ? 16 : 0));
          float v2 = (float)((ql[l] >> 4) + ((qh[l] & u2) ? 16 : 0));
          sa += v1 * a;
          sb += v2 * c;
          xa_s += a;
          xb_s += c;
        }
        acc[t] += d * s1 * sa - dmin * m1 * xa_s + d * s2 * sb - dmin * m2 * xb_s;
      }
      u1 <<= 2;
      u2 <<= 2;
    }
  }
  for (uint t = 0; t < T; t++) y[t * rows + r] = acc[t];
}

kernel void mv_q6_k(global const uchar *W, global const float *x, global float *y, uint cols, uint rowBytes, uint rows, uint T) {
  uint r = get_global_id(0);
  if (r >= rows) return;
  global const uchar *row = W + (size_t)r * rowBytes;
  float acc[MAXT];
  for (uint t = 0; t < T; t++) acc[t] = 0.0f;
  uint nb = cols / 256;
  for (uint b = 0; b < nb; b++) {
    global const uchar *blk = row + b * 210;
    float d = rdh(blk + 208);
    for (int hf = 0; hf < 2; hf++) {
      global const uchar *l0 = blk + hf * 64;
      global const uchar *h0 = blk + 128 + hf * 32;
      global const uchar *s0 = blk + 192 + hf * 8;
      uint base = b * 256 + hf * 128;
      for (uint t = 0; t < T; t++) {
        global const float *xv = x + t * cols + base;
        float rr[8] = {0, 0, 0, 0, 0, 0, 0, 0};
        for (int l = 0; l < 32; l++) {
          int is = l >> 4;
          uchar hh = h0[l];
          rr[is] += (float)((int)((l0[l] & 0x0f) | ((hh & 3) << 4)) - 32) * xv[l];
          rr[2 + is] += (float)((int)((l0[l + 32] & 0x0f) | (((hh >> 2) & 3) << 4)) - 32) * xv[l + 32];
          rr[4 + is] += (float)((int)((l0[l] >> 4) | (((hh >> 4) & 3) << 4)) - 32) * xv[l + 64];
          rr[6 + is] += (float)((int)((l0[l + 32] >> 4) | (((hh >> 6) & 3) << 4)) - 32) * xv[l + 96];
        }
        float s = 0.0f;
        for (int k = 0; k < 8; k++) s += (float)((char)s0[k]) * rr[k];
        acc[t] += d * s;
      }
    }
  }
  for (uint t = 0; t < T; t++) y[t * rows + r] = acc[t];
}

kernel void mv_f16(global const uchar *W, global const float *x, global float *y, uint cols, uint rowBytes, uint rows, uint T) {
  uint r = get_global_id(0);
  if (r >= rows) return;
  global const uchar *row = W + (size_t)r * rowBytes;
  float acc[MAXT];
  for (uint t = 0; t < T; t++) acc[t] = 0.0f;
  for (uint c = 0; c < cols; c++) {
    float w = rdh(row + 2 * c);
    for (uint t = 0; t < T; t++) acc[t] += w * x[t * cols + c];
  }
  for (uint t = 0; t < T; t++) y[t * rows + r] = acc[t];
}
