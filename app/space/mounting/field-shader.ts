// FIELD_MAX_RINGS is the most grooves the field engraves.
export const FIELD_MAX_RINGS = 10

// FIELD_MAX_LIGHTS is the light slot count: each moon is a head plus two trail
// samples, and a field carries at most four moons.
export const FIELD_MAX_LIGHTS = 12

// FIELD_VS draws one full-screen triangle.
export const FIELD_VS = `#version 300 es
in vec2 p; void main() { gl_Position = vec4(p, 0.0, 1.0); }`

// FIELD_FS lights the engraved field: Carrier grooves (modulated rings on a
// tilted plane) cut into lathe-turned black anodized metal, the moons as
// lights riding the grooves, and the Iris exit. Every tuning constant is
// baked in at the value chosen for the shipped screen; changing the look
// means changing these constants. Coordinates are CSS px from the pane
// centre, y down.
//
// Uniforms: uRes drawing buffer size; uDpr device px per CSS px; uTime
// seconds; uMaxRho field radius; uRing/uWave ring radius and waveform
// (amplitude, lobes, phase); uL/uC lights (x, y, intensity, height; rgb,
// core); uExit (front px along the contour coordinate, strength, 1 while
// exiting); uExitBlur front travel since the last frame; uOut (P3 output,
// highlight headroom, light saturation).
export const FIELD_FS = `#version 300 es
precision highp float;
out vec4 o;
uniform vec2 uRes;
uniform float uDpr, uTime, uMaxRho, uExitBlur;
uniform int uRingN; uniform float uRing[${FIELD_MAX_RINGS}]; uniform vec3 uWave[${FIELD_MAX_RINGS}];
uniform int uCount; uniform vec4 uL[${FIELD_MAX_LIGHTS}]; uniform vec4 uC[${FIELD_MAX_LIGHTS}];
uniform vec3 uExit, uOut;
const vec3 BG = vec3(0.1137, 0.1059, 0.1059);
const vec3 P0 = vec3(0.95, 0.45, 0.5), P1 = vec3(0.95, 0.6, 0.4);
const vec3 F0 = vec3(0.82, 0.87, 1.0);
const vec2 TCS = vec2(0.91308, 0.40776); // cos and sin of the 0.42 rad tilt
const float RATIO = 0.8, DEPTH = 4.5, W = 2.4, SHINE = 0.6, ROUGH = 0.12, BREATHE = 0.06;
const float TAU = 6.2831853;
const mat3 P3M = mat3(0.8224621, 0.0331941, 0.0170827, 0.1775380, 0.9668058, 0.0723974, 0.0, 0.0, 0.9105199);
const vec3 P3Y = vec3(0.2289746, 0.6917385, 0.0792869);
const vec3 LUM = vec3(0.2126, 0.7152, 0.0722);

float hash(float n) { return fract(sin(n * 91.345) * 47453.5453); }
float hash2(vec2 p) { return fract(sin(dot(p, vec2(12.9898, 78.233))) * 43758.5453); }
float vnoise(vec2 p) {
  vec2 i = floor(p), f = fract(p); f = f * f * (3.0 - 2.0 * f);
  return mix(mix(hash2(i), hash2(i + vec2(1, 0)), f.x), mix(hash2(i + vec2(0, 1)), hash2(i + 1.0), f.x), f.y);
}
vec3 toLin(vec3 c) { return mix(c / 12.92, pow((max(c, 0.0) + 0.055) / 1.055, vec3(2.4)), step(0.04045, c)); }
vec3 toEnc(vec3 c) { return mix(c * 12.92, 1.055 * pow(max(c, 0.0), vec3(1.0 / 2.4)) - 0.055, step(0.0031308, c)); }
// shoulder rolls highlights into headroom h on the brightest channel with a
// rational tail, so hue holds and moon cores keep a gradient.
vec3 shoulder(vec3 x, float h) {
  float m = max(max(x.r, x.g), x.b), k = 0.6 * h;
  if (m <= k) return x;
  float y = (m - k) / (h - k), mm = k + (h - k) * y / (1.0 + y);
  return mix(x * (mm / m), vec3(mm), 0.5 * smoothstep(1.0, 12.0, y));
}
vec3 desat(vec3 c) { return mix(vec3(dot(c, LUM)), c, 0.45); }
vec2 fromE(vec2 e) { return vec2(e.x * TCS.x - e.y * TCS.y, e.x * TCS.y + e.y * TCS.x); }
vec2 cgrad(int i, vec2 rh, vec2 tn, float th, float ir) {
  vec3 w = uWave[i];
  vec2 gp = rh - tn * (w.x * w.y * cos(w.y * th + w.z) * ir);
  return fromE(vec2(gp.x, gp.y / RATIO));
}

void main() {
  vec2 q = vec2(gl_FragCoord.x - uRes.x * 0.5, uRes.y * 0.5 - gl_FragCoord.y) / uDpr;

  // Nearest groove: screen distance d, unit normal nd away from it, plane
  // radius rho, and the contour coordinate u (each ring's radius on its
  // groove, blended between neighbours) with its screen gradient gu. Rings
  // never cross, so only the two bracketing the pixel take gradients.
  vec2 e = vec2(q.x * TCS.x + q.y * TCS.y, -q.x * TCS.y + q.y * TCS.x);
  vec2 pp = vec2(e.x, e.y / RATIO);
  float rho = length(pp);
  vec2 rh = pp / max(rho, 1e-3), tn = vec2(-rh.y, rh.x);
  float th = atan(pp.y, pp.x), ir = 1.0 / max(rho, 1.0);
  int ia = -1, ib = -1; float fa = 0.0, fb = 0.0;
  for (int i = 0; i < ${FIELD_MAX_RINGS}; i++) {
    if (i >= uRingN) break;
    vec3 w = uWave[i];
    float fi = rho - uRing[i] - w.x * sin(w.y * th + w.z);
    if (fi >= 0.0) { ia = i; fa = fi; } else if (ib < 0) { ib = i; fb = fi; }
  }
  vec2 ga = ia >= 0 ? cgrad(ia, rh, tn, th, ir) : vec2(0.0);
  vec2 gb = ib >= 0 ? cgrad(ib, rh, tn, th, ir) : vec2(0.0);
  float la = max(length(ga), 1e-4), lb = max(length(gb), 1e-4);
  float d = 1e9, u = 0.0; vec2 nd = vec2(1.0, 0.0), gu = vec2(0.0);
  if (ia >= 0) { d = fa / la; nd = ga / la; u = uRing[ia] + fa; gu = ga; }
  if (ib >= 0 && -fb / lb < d) { d = -fb / lb; nd = -gb / lb; }
  if (ib >= 0 && ia < 0) { u = uRing[ib] + fb; gu = gb; }
  if (ia >= 0 && ib >= 0) {
    float dR = uRing[ib] - uRing[ia], den = fa - fb;
    u = uRing[ia] + dR * fa / den;
    gu = dR * (fa * gb - fb * ga) / (den * den);
  }

  // The engraving fades out toward the field's edge; the metal face fills
  // the whole pane.
  float rr = rho / uMaxRho;
  float f = clamp(1.0 - pow(rr, 6.0), 0.0, 1.0); f = f * f * (3.0 - 2.0 * f);

  // V-cut with a slightly rounded floor and lip; t is 0 on the centre line
  // and 1 at the lip, and the height gradient is analytic.
  float t = d / W;
  float s0 = clamp((t - 0.12) / 0.88, 0.0, 1.0);
  float dep = (1.0 - mix(s0, s0 * s0 * (3.0 - 2.0 * s0), 0.35)) * f;
  float slope = ((t > 0.12 && t < 1.0) ? mix(1.0, 6.0 * s0 * (1.0 - s0), 0.35) / (0.88 * W) : 0.0) * f;
  vec2 gh = DEPTH * (1.0 + BREATHE * sin(uTime * TAU / 11.3)) * slope * nd;

  // Lathe finish turned along the contours, plus finer tool chatter.
  vec2 un = gu / max(length(gu), 1e-4);
  float bi = floor(u * 1.25);
  vec2 gm = un * (0.6 * sin(u * 1.9) + 0.4 * sin(u * 0.73 + 1.3));
  gm += un * 0.6 * sin(u * 4.2 + 6.2832 * hash(bi + 7.0));
  vec3 T = vec3(-un.y, un.x, 0.0);
  float lathe = 0.55 + 0.45 * hash(bi);
  gh += gm * 0.02 * clamp(uDpr - 0.5, 0.0, 1.0) * (1.0 - dep);

  // Iris swell: one crest 42 px ahead of the opening tilts the normal; its
  // width grows with the front's travel since the last frame (motion blur).
  bool exiting = uExit.z > 0.5;
  float wEnv = 0.0;
  if (exiting) {
    float sg = sqrt(784.0 + 0.25 * uExitBlur * uExitBlur);
    float x = (u - uExit.x - 42.0) / sg, kx = 1.3 * x;
    wEnv = exp(-0.5 * x * x);
    gh += 10.0 * uExit.y * wEnv * (-x * cos(kx) - 1.3 * sin(kx)) / sg * gu;
  }
  vec3 n = normalize(vec3(-gh, 1.0));

  // Key side: the wall and lip facing the key light are lit, the far edge
  // shaded with a soft occlusion past it.
  const vec3 key = vec3(-0.3714, -0.6499, 0.6641);
  float facing = dot(-nd, normalize(key.xy));
  float litSide = smoothstep(-0.1, 0.6, facing), softSide = smoothstep(0.1, -0.6, facing);
  float lipD = (t - 1.0) * W / mix(0.6, 0.38, litSide);
  float lip = exp(-lipD * lipD) * f;
  float wall = smoothstep(0.1, 0.3, t) * (1.0 - smoothstep(0.9, 1.05, t)) * f;

  float rv = (0.65 * vnoise(q / 70.0) + 0.35 * vnoise(q / 23.0 + 3.7)) * 2.0 - 1.0;
  float shine = SHINE * (1.0 + ROUGH * rv) * (1.0 + 0.8 * BREATHE * sin(uTime * TAU / 17.9 + 1.0));
  lathe *= 1.0 + 0.5 * ROUGH * rv;
  vec3 base = BG * (1.0 - dep * 0.62);
  float out1 = max(t - 1.0, 0.0);
  base *= 1.0 - 0.22 * f * softSide * exp(-out1 * out1 * 1.2) * step(0.9, t);
  base += vec3(0.07) * lip * litSide;
  base += vec3(0.08) * (dot(n, key) - key.z);
  vec3 lit = vec3(0.0);

  // The planet: a soft desaturated light at the centre, breathing on 2 s.
  float breathe = 0.5 + 0.5 * sin(uTime * TAU / 2.0 - 1.5708);
  {
    vec3 ld = normalize(vec3(-q, 40.0));
    float att = 1.0 / (1.0 + dot(q, q) / (220.0 * 220.0));
    float diff = max(dot(n, ld), 0.0);
    float spec = pow(max(dot(n, normalize(ld + vec3(0, 0, 1))), 0.0), 30.0);
    vec3 lc = desat(mix(P0, P1, 0.5 + 0.5 * sin(atan(q.y, q.x) + uTime * 0.2)));
    lit += lc * att * (0.05 * diff + 0.14 * spec * lathe + 0.008 + 0.02 * lip) * (0.7 + 0.3 * breathe);
  }

  // Moons: diffuse, specular, a weak anisotropic streak across the turning
  // marks, haze, and near the moon a glint along its own groove plus the
  // moon itself, a warm core widened by the pixel footprint.
  const float iMoon = 1.0 / (22.0 * 22.0), iStreak = 1.0 / (200.0 * 200.0);
  const float iGlow = 0.5 / (9.0 * 9.0), iHaze = 0.5 / (46.0 * 46.0);
  const float iDot = 0.5 / (1.4 * 1.4), iGlint = 0.5 / (10.0 * 10.0);
  const float nearCut = 9.0 * 100.0 + 9.0 * 81.0;
  float hot = sqrt(uOut.y);
  vec3 dotC = vec3(0.0);
  for (int i = 0; i < ${FIELD_MAX_LIGHTS}; i++) {
    if (i >= uCount) break;
    vec4 l = uL[i];
    vec3 lc = uC[i].rgb;
    vec2 dq = l.xy - q;
    float d2 = dot(dq, dq);
    vec3 ld = normalize(vec3(dq, l.w));
    vec3 hv = normalize(ld + vec3(0, 0, 1));
    float diff = max(dot(n, ld), 0.0);
    float spec = pow(max(dot(n, hv), 0.0), 64.0 * shine);
    float tt = dot(T, hv);
    float aniso = pow(max(0.0, 1.0 - tt * tt), 80.0 * shine) * lathe / (1.0 + d2 * iStreak);
    vec3 c = lc * (l.z / (1.0 + d2 * iMoon) * (0.26 * diff + 0.7 * spec * lathe)
      + 0.06 * l.z * aniso + l.z * 0.2 * lip * diff / (1.0 + d2 * iGlint * 0.25));
    c += desat(lc) * l.z * 0.018 * exp(-d2 * iHaze);
    if (d2 < nearCut) {
      float al = dot(dq, vec2(-nd.y, nd.x)), ac = dot(dq, nd);
      float glint = exp(-(0.6 * al * al + 10.0 * ac * ac) * iGlint) * (wall + 0.6 * lip) * (0.8 + 0.2 * lathe) * l.z * 0.2
        * (0.45 + 0.55 * pow(max(dot(n, hv), 0.0), 6.0));
      c += lc * l.z * 0.5 * dep * exp(-d2 * iGlow);
      c += mix(lc, vec3(1.0), 0.5) * glint * hot;
      float pv = 0.45 / (uDpr * uDpr);
      float vA = 0.5 / (0.45 * iDot), vC = 0.5 / (1.6 * iDot);
      float dk = sqrt(vA * vC / ((vA + pv) * (vC + pv))) * exp(-0.5 * (al * al / (vA + pv) + ac * ac / (vC + pv)));
      dotC += mix(lc, vec3(1.0, 0.94, 0.84), 0.8 * dk * dk) * dk * uC[i].a * l.z * 0.9 * uOut.y;
    }
    lit += c;
  }

  // Reflections take the metal's colour; the face follows its tone and hue.
  base *= 0.55 * mix(vec3(1.0), F0 / dot(F0, LUM), 0.4);
  lit = lit * F0 + dotC;
  {
    // The icon's colours bounce faintly onto the metal around the well.
    float r = length(q); vec2 dir = q / max(r, 1.0);
    vec3 ic = vec3(0.25, 0.85, 1.0) * max(0.0, dot(dir, vec2(-0.2, 0.98)))
      + vec3(1.0, 0.68, 0.3) * max(0.0, dot(dir, vec2(0.87, 0.5)))
      + vec3(1.0, 0.62, 0.35) * 0.7 * max(0.0, dot(dir, vec2(-0.87, -0.5)))
      + vec3(0.95, 0.3, 0.75) * max(0.0, dot(dir, vec2(-0.45, -0.89)));
    lit += ic * 0.035 * exp(-max(r - 44.0, 0.0) / 30.0) * (0.5 + 4.0 * max(0.0, dot(n.xy, -dir))) * (1.0 - 0.6 * dep);
  }
  float a = 1.0;
  if (exiting) {
    // The swell carries a planet coloured light low from the centre, caught
    // by its leading slope and the groove walls facing in. The opening
    // trails the crest.
    vec3 pc = mix(P0, P1, 0.5 + 0.5 * sin(atan(q.y, q.x)));
    vec3 ld = normalize(vec3(-0.85 * un, 0.5)), hv = normalize(ld + vec3(0.0, 0.0, 1.0));
    float sp = pow(max(dot(n, hv), 0.0), 28.0 * shine);
    float cut = 1.3 * dep + 0.9 * lip + 0.04;
    lit += mix(pc, vec3(1.0), 0.3) * wEnv * uExit.y * (0.05 * max(dot(n, ld), 0.0) + 1.3 * sp * (0.6 + 0.4 * lathe) * (0.06 + cut)) * hot;
    a = smoothstep(uExit.x - 26.0 - 0.5 * uExitBlur, uExit.x + 6.0, u);
  }

  // Light in linear space; P3 output gets a little more light saturation;
  // highlights roll into the headroom; triangular dither against banding.
  vec3 b = toLin(base), lt = toLin(base + lit) - b;
  if (uOut.x > 0.5) {
    b = P3M * b; lt = P3M * lt;
    float L = dot(lt, P3Y);
    lt = max(vec3(L) + (lt - L) * uOut.z, 0.0);
  }
  vec3 col = toEnc(shoulder(b + lt, uOut.y));
  vec2 dz = gl_FragCoord.xy + fract(uTime) * 61.0;
  col += (hash2(dz) + hash2(dz + 17.31) - 1.0) / (uOut.y > 1.0 ? 1024.0 : 255.0);
  o = vec4(col * a, a);
}`
