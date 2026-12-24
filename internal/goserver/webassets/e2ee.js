'use strict';
(() => {
  // Water E2EE v2 (WTE2):
  // - Ephemeral X25519 ECDH + Out-of-Band PSK (2-step HKDF-SHA256 chaining) -> PFS + Mutual Auth
  // - Transcript binding (cipher, server_id, device_id, nonces, ephemeral pubkeys)
  // - Native WebCrypto priority (Chrome/Safari iOS/Android/Desktop/Linux):
  //     Non-extractable HMAC-SHA256 CryptoKey in IndexedDB + Native X25519 + Native AES-256-GCM
  // - Pure-JS RFC 7748 X25519 + RFC 8439 ChaCha20-Poly1305 fallback for plain LAN HTTP
  // - Lockstep key ratcheting every 2^20 frames
  const encoder = new TextEncoder();
  const PREFIX = new Uint8Array([0x57, 0x54, 0x45, 0x32]); // "WTE2"
  const INFO_KEYS = encoder.encode('water-e2ee-v2-keys');
  const INFO_REKEY = encoder.encode('water-e2ee-v2-rekey');
  const REKEY_INTERVAL = 1n << 20n;
  const IDB_NAME = 'water-e2ee-v2';
  const IDB_STORE = 'keys';
  const LS_KEY = 'water.web.e2ee';

  const subtle = globalThis.crypto?.subtle || null;
  let memoryRawKey = '';

  function toBase64Url(bytes) {
    let bin = '';
    for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
    return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  }

  function fromBase64Url(str) {
    const pad = str.length % 4 === 0 ? '' : '='.repeat(4 - (str.length % 4));
    const bin = atob(str.replace(/-/g, '+').replace(/_/g, '/') + pad);
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out;
  }

  function randomBytes(n) {
    const out = new Uint8Array(n);
    crypto.getRandomValues(out);
    return out;
  }

  function constTimeEqual(a, b) {
    if (a.length !== b.length) return false;
    let diff = 0;
    for (let i = 0; i < a.length; i++) diff |= a[i] ^ b[i];
    return diff === 0;
  }

  // --- IndexedDB storage for non-extractable WebCrypto HMAC-SHA256 root keys ---
  function openKeyDB() {
    return new Promise((resolve, reject) => {
      if (!globalThis.indexedDB) { resolve(null); return; }
      const req = indexedDB.open(IDB_NAME, 1);
      req.onupgradeneeded = () => {
        if (!req.result.objectStoreNames.contains(IDB_STORE)) req.result.createObjectStore(IDB_STORE);
      };
      req.onsuccess = () => resolve(req.result);
      req.onerror = () => reject(req.error);
    });
  }

  async function idbPut(key, val) {
    const db = await openKeyDB();
    if (!db) return false;
    return new Promise((resolve, reject) => {
      const tx = db.transaction(IDB_STORE, 'readwrite');
      tx.objectStore(IDB_STORE).put(val, key);
      tx.oncomplete = () => { db.close(); resolve(true); };
      tx.onerror = () => { db.close(); reject(tx.error); };
    });
  }

  async function idbGet(key) {
    const db = await openKeyDB();
    if (!db) return null;
    return new Promise((resolve, reject) => {
      const tx = db.transaction(IDB_STORE, 'readonly');
      const req = tx.objectStore(IDB_STORE).get(key);
      req.onsuccess = () => { db.close(); resolve(req.result || null); };
      req.onerror = () => { db.close(); reject(req.error); };
    });
  }

  async function idbDelete(key) {
    const db = await openKeyDB();
    if (!db) return;
    return new Promise((resolve) => {
      const tx = db.transaction(IDB_STORE, 'readwrite');
      tx.objectStore(IDB_STORE).delete(key);
      tx.oncomplete = () => { db.close(); resolve(); };
      tx.onerror = () => { db.close(); resolve(); };
    });
  }

  function loadFallbackKey() {
    try {
      const saved = JSON.parse(localStorage.getItem(LS_KEY) || '{}');
      if (saved.version === 1 && typeof saved.key === 'string' && /^[A-Za-z0-9_-]{43}$/.test(saved.key)) return saved.key;
    } catch {}
    return memoryRawKey;
  }

  function saveFallbackKey(keyB64) {
    memoryRawKey = keyB64 || '';
    try {
      if (keyB64) localStorage.setItem(LS_KEY, JSON.stringify({ version: 1, key: keyB64 }));
      else localStorage.removeItem(LS_KEY);
    } catch {}
  }

  async function storeRootKey(origin, keyB64) {
    if (!keyB64) { await clearRootKey(origin); return; }
    const raw = fromBase64Url(keyB64);
    if (raw.length !== 32) throw new Error('Invalid E2EE root key');
    if (subtle) {
      try {
        const cryptoKey = await subtle.importKey('raw', raw, { name: 'HMAC', hash: 'SHA-256' }, false, ['sign']);
        const stored = await idbPut(origin, cryptoKey);
        if (stored) {
          // Remove any legacy plaintext copy from localStorage once secured in IndexedDB.
          saveFallbackKey('');
          return;
        }
      } catch {}
    }
    saveFallbackKey(keyB64);
  }

  async function hasRootKey(origin) {
    if (subtle) {
      try { if (await idbGet(origin)) return true; } catch {}
    }
    return Boolean(loadFallbackKey());
  }

  async function clearRootKey(origin) {
    saveFallbackKey('');
    try { await idbDelete(origin); } catch {}
  }

  async function signWithRootKey(origin, data) {
    if (subtle) {
      try {
        const key = await idbGet(origin);
        if (key) {
          const sig = await subtle.sign('HMAC', key, data);
          return new Uint8Array(sig);
        }
      } catch {}
    }
    const rawB64 = loadFallbackKey();
    if (!rawB64) throw new Error('Missing local E2EE root key');
    const raw = fromBase64Url(rawB64);
    if (subtle) {
      const key = await subtle.importKey('raw', raw, { name: 'HMAC', hash: 'SHA-256' }, false, ['sign']);
      return new Uint8Array(await subtle.sign('HMAC', key, data));
    }
    return hmacSha256JS(raw, data);
  }

  // --- Pure-JS SHA-256 / HMAC / HKDF (for plain LAN HTTP fallback) ---
  const K256 = new Uint32Array([
    0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
    0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
    0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
    0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
    0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
    0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
    0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
    0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
  ]);
  const rotr = (x, n) => (x >>> n) | (x << (32 - n));

  function sha256JS(msg) {
    const bitLen = msg.length * 8;
    const padLen = ((msg.length + 9 + 63) & ~63);
    const buf = new Uint8Array(padLen);
    buf.set(msg);
    buf[msg.length] = 0x80;
    const dv = new DataView(buf.buffer);
    dv.setUint32(padLen - 8, Math.floor(bitLen / 0x100000000), false);
    dv.setUint32(padLen - 4, bitLen >>> 0, false);

    let h0 = 0x6a09e667, h1 = 0xbb67ae85, h2 = 0x3c6ef372, h3 = 0xa54ff53a;
    let h4 = 0x510e527f, h5 = 0x9b05688c, h6 = 0x1f83d9ab, h7 = 0x5be0cd19;
    const w = new Uint32Array(64);
    for (let off = 0; off < padLen; off += 64) {
      for (let i = 0; i < 16; i++) w[i] = dv.getUint32(off + i * 4, false);
      for (let i = 16; i < 64; i++) {
        const s0 = rotr(w[i - 15], 7) ^ rotr(w[i - 15], 18) ^ (w[i - 15] >>> 3);
        const s1 = rotr(w[i - 2], 17) ^ rotr(w[i - 2], 19) ^ (w[i - 2] >>> 10);
        w[i] = (w[i - 16] + s0 + w[i - 7] + s1) >>> 0;
      }
      let a = h0, b = h1, c = h2, d = h3, e = h4, f = h5, g = h6, h = h7;
      for (let i = 0; i < 64; i++) {
        const S1 = rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25);
        const ch = (e & f) ^ (~e & g);
        const t1 = (h + S1 + ch + K256[i] + w[i]) >>> 0;
        const S0 = rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22);
        const maj = (a & b) ^ (a & c) ^ (b & c);
        const t2 = (S0 + maj) >>> 0;
        h = g; g = f; f = e; e = (d + t1) >>> 0;
        d = c; c = b; b = a; a = (t1 + t2) >>> 0;
      }
      h0 = (h0 + a) >>> 0; h1 = (h1 + b) >>> 0; h2 = (h2 + c) >>> 0; h3 = (h3 + d) >>> 0;
      h4 = (h4 + e) >>> 0; h5 = (h5 + f) >>> 0; h6 = (h6 + g) >>> 0; h7 = (h7 + h) >>> 0;
    }
    const out = new Uint8Array(32);
    const odv = new DataView(out.buffer);
    [h0, h1, h2, h3, h4, h5, h6, h7].forEach((v, i) => odv.setUint32(i * 4, v, false));
    return out;
  }

  function hmacSha256JS(key, data) {
    const k = key.length > 64 ? sha256JS(key) : key;
    const ipad = new Uint8Array(64 + data.length);
    const opad = new Uint8Array(64 + 32);
    for (let i = 0; i < 64; i++) {
      const kb = i < k.length ? k[i] : 0;
      ipad[i] = kb ^ 0x36;
      opad[i] = kb ^ 0x5c;
    }
    ipad.set(data, 64);
    opad.set(sha256JS(ipad), 64);
    return sha256JS(opad);
  }

  function hkdfSha256JS(ikm, salt, info, length) {
    const s = salt && salt.length ? salt : new Uint8Array(32);
    const prk = hmacSha256JS(s, ikm);
    const out = new Uint8Array(length);
    let prev = new Uint8Array(0);
    let offset = 0;
    for (let ctr = 1; offset < length; ctr++) {
      const input = new Uint8Array(prev.length + info.length + 1);
      input.set(prev, 0);
      input.set(info, prev.length);
      input[prev.length + info.length] = ctr;
      prev = hmacSha256JS(prk, input);
      const take = Math.min(prev.length, length - offset);
      out.set(prev.subarray(0, take), offset);
      offset += take;
    }
    return out;
  }

  async function sha256(msg) {
    if (subtle) return new Uint8Array(await subtle.digest('SHA-256', msg));
    return sha256JS(msg);
  }

  async function hmacSha256(keyBytes, data) {
    if (subtle) {
      const k = await subtle.importKey('raw', keyBytes, { name: 'HMAC', hash: 'SHA-256' }, false, ['sign']);
      return new Uint8Array(await subtle.sign('HMAC', k, data));
    }
    return hmacSha256JS(keyBytes, data);
  }

  async function hkdfSha256(ikm, salt, info, length) {
    if (subtle) {
      const base = await subtle.importKey('raw', ikm, 'HKDF', false, ['deriveBits']);
      const bits = await subtle.deriveBits({ name: 'HKDF', hash: 'SHA-256', salt: salt || new Uint8Array(32), info }, base, length * 8);
      return new Uint8Array(bits);
    }
    return hkdfSha256JS(ikm, salt, info, length);
  }

  // --- Pure-JS RFC 7748 X25519 (Montgomery ladder over F_{2^255-19}) ---
  const P25519 = (1n << 255n) - 19n;
  const A24 = 121665n;
  const modP = x => { const r = x % P25519; return r < 0n ? r + P25519 : r; };
  function modPow(base, exp) {
    let res = 1n, b = modP(base), e = exp;
    while (e > 0n) {
      if (e & 1n) res = (res * b) % P25519;
      b = (b * b) % P25519;
      e >>= 1n;
    }
    return res;
  }
  function leToBigInt(bytes) {
    let v = 0n;
    for (let i = bytes.length - 1; i >= 0; i--) v = (v << 8n) | BigInt(bytes[i]);
    return v;
  }
  function bigIntToLE32(v) {
    const out = new Uint8Array(32);
    let x = modP(v);
    for (let i = 0; i < 32; i++) { out[i] = Number(x & 0xffn); x >>= 8n; }
    return out;
  }
  function x25519JS(scalarBytes, uBytes) {
    const k = new Uint8Array(scalarBytes);
    k[0] &= 248; k[31] &= 127; k[31] |= 64;
    const uArr = new Uint8Array(uBytes);
    uArr[31] &= 127;
    const u = modP(leToBigInt(uArr));
    const scalar = leToBigInt(k);

    let x1 = u, x2 = 1n, z2 = 0n, x3 = u, z3 = 1n, swap = 0n;
    for (let t = 254; t >= 0; t--) {
      const kt = (scalar >> BigInt(t)) & 1n;
      swap ^= kt;
      if (swap) { [x2, x3] = [x3, x2]; [z2, z3] = [z3, z2]; }
      swap = kt;
      const A = modP(x2 + z2), AA = modP(A * A);
      const B = modP(x2 - z2), BB = modP(B * B);
      const E = modP(AA - BB);
      const C = modP(x3 + z3), D = modP(x3 - z3);
      const DA = modP(D * A), CB = modP(C * B);
      x3 = modP((DA + CB) * (DA + CB));
      z3 = modP(x1 * modP((DA - CB) * (DA - CB)));
      x2 = modP(AA * BB);
      z2 = modP(E * modP(AA + modP(A24 * E)));
    }
    if (swap) { [x2, x3] = [x3, x2]; [z2, z3] = [z3, z2]; }
    const out = bigIntToLE32(modP(x2 * modPow(z2, P25519 - 2n)));
    let zero = 0;
    for (let i = 0; i < 32; i++) zero |= out[i];
    if (zero === 0) throw new Error('Invalid X25519 shared secret');
    return out;
  }

  async function generateX25519() {
    if (subtle) {
      try {
        const pair = await subtle.generateKey({ name: 'X25519' }, false, ['deriveBits']);
        const pub = new Uint8Array(await subtle.exportKey('raw', pair.publicKey));
        return { native: true, priv: pair.privateKey, pub };
      } catch {}
    }
    const priv = randomBytes(32);
    const base = new Uint8Array(32); base[0] = 9;
    const pub = x25519JS(priv, base);
    return { native: false, priv, pub };
  }

  async function deriveX25519(eph, peerPubBytes) {
    if (eph.native && subtle) {
      const peerKey = await subtle.importKey('raw', peerPubBytes, { name: 'X25519' }, false, []);
      const bits = await subtle.deriveBits({ name: 'X25519', public: peerKey }, eph.priv, 256);
      const out = new Uint8Array(bits);
      let zero = 0;
      for (let i = 0; i < 32; i++) zero |= out[i];
      if (zero === 0) throw new Error('Invalid X25519 shared secret');
      return out;
    }
    return x25519JS(eph.priv, peerPubBytes);
  }

  // --- Pure-JS ChaCha20-Poly1305 (RFC 8439, for plain LAN HTTP fallback) ---
  const rotl = (v, n) => ((v << n) | (v >>> (32 - n))) >>> 0;
  function qround(s, a, b, c, d) {
    s[a] = (s[a] + s[b]) >>> 0; s[d] = rotl(s[d] ^ s[a], 16);
    s[c] = (s[c] + s[d]) >>> 0; s[b] = rotl(s[b] ^ s[c], 12);
    s[a] = (s[a] + s[b]) >>> 0; s[d] = rotl(s[d] ^ s[a], 8);
    s[c] = (s[c] + s[d]) >>> 0; s[b] = rotl(s[b] ^ s[c], 7);
  }
  function chacha20Block(key, counter, nonce) {
    const kdv = new DataView(key.buffer, key.byteOffset, 32);
    const ndv = new DataView(nonce.buffer, nonce.byteOffset, 12);
    const init = new Uint32Array([
      0x61707865, 0x3320646e, 0x79622d32, 0x6b206574,
      kdv.getUint32(0, true), kdv.getUint32(4, true), kdv.getUint32(8, true), kdv.getUint32(12, true),
      kdv.getUint32(16, true), kdv.getUint32(20, true), kdv.getUint32(24, true), kdv.getUint32(28, true),
      counter >>> 0,
      ndv.getUint32(0, true), ndv.getUint32(4, true), ndv.getUint32(8, true),
    ]);
    const st = new Uint32Array(init);
    for (let i = 0; i < 10; i++) {
      qround(st, 0, 4, 8, 12); qround(st, 1, 5, 9, 13); qround(st, 2, 6, 10, 14); qround(st, 3, 7, 11, 15);
      qround(st, 0, 5, 10, 15); qround(st, 1, 6, 11, 12); qround(st, 2, 7, 8, 13); qround(st, 3, 4, 9, 14);
    }
    const out = new Uint8Array(64);
    const odv = new DataView(out.buffer);
    for (let i = 0; i < 16; i++) odv.setUint32(i * 4, (st[i] + init[i]) >>> 0, true);
    return out;
  }
  function chacha20XOR(key, counter, nonce, input) {
    const out = new Uint8Array(input.length);
    for (let off = 0, blk = counter; off < input.length; off += 64, blk++) {
      const ks = chacha20Block(key, blk, nonce);
      const n = Math.min(64, input.length - off);
      for (let i = 0; i < n; i++) out[off + i] = input[off + i] ^ ks[i];
    }
    return out;
  }
  const P1305 = (1n << 130n) - 5n;
  const CLAMP = 0x0ffffffc0ffffffc0ffffffc0fffffffn;
  function poly1305Mac(otk, msg) {
    const r = leToBigInt(otk.subarray(0, 16)) & CLAMP;
    const s = leToBigInt(otk.subarray(16, 32));
    let acc = 0n;
    for (let off = 0; off < msg.length; off += 16) {
      const chunk = msg.subarray(off, Math.min(off + 16, msg.length));
      const n = leToBigInt(chunk) + (1n << BigInt(chunk.length * 8));
      acc = ((acc + n) * r) % P1305;
    }
    acc = (acc + s) & ((1n << 128n) - 1n);
    const tag = new Uint8Array(16);
    for (let i = 0; i < 16; i++) tag[i] = Number((acc >> BigInt(i * 8)) & 0xffn);
    return tag;
  }
  function poly1305Input(aad, ct) {
    const padA = (16 - (aad.length % 16)) % 16;
    const padC = (16 - (ct.length % 16)) % 16;
    const total = aad.length + padA + ct.length + padC + 16;
    const buf = new Uint8Array(total);
    buf.set(aad, 0);
    buf.set(ct, aad.length + padA);
    const dv = new DataView(buf.buffer);
    dv.setBigUint64(total - 16, BigInt(aad.length), true);
    dv.setBigUint64(total - 8, BigInt(ct.length), true);
    return buf;
  }
  function chachaSeal(key, nonce, plain, aad) {
    const otk = chacha20Block(key, 0, nonce).subarray(0, 32);
    const ct = chacha20XOR(key, 1, nonce, plain);
    const tag = poly1305Mac(otk, poly1305Input(aad, ct));
    const out = new Uint8Array(ct.length + 16);
    out.set(ct, 0); out.set(tag, ct.length);
    return out;
  }
  function chachaOpen(key, nonce, sealed, aad) {
    if (sealed.length < 16) throw new Error('E2EE ciphertext too short');
    const ct = sealed.subarray(0, sealed.length - 16);
    const tag = sealed.subarray(sealed.length - 16);
    const otk = chacha20Block(key, 0, nonce).subarray(0, 32);
    const expected = poly1305Mac(otk, poly1305Input(aad, ct));
    if (!constTimeEqual(tag, expected)) throw new Error('E2EE authentication failed');
    return chacha20XOR(key, 1, nonce, ct);
  }

  function nonceAndAad(seq) {
    const nonce = new Uint8Array(12);
    new DataView(nonce.buffer).setBigUint64(4, seq, false);
    const aad = new Uint8Array(12);
    aad.set(PREFIX, 0);
    new DataView(aad.buffer).setBigUint64(4, seq, false);
    return { nonce, aad };
  }

  async function buildTranscript(cipherName, serverID, deviceID, clientNonce, serverNonce, clientPub, serverPub) {
    const fields = [
      encoder.encode('water-e2ee-v2'),
      encoder.encode(cipherName),
      encoder.encode(serverID),
      encoder.encode(deviceID),
      clientNonce,
      serverNonce,
      clientPub,
      serverPub,
    ];
    let total = 0;
    for (const f of fields) total += 4 + f.length;
    const buf = new Uint8Array(total);
    const dv = new DataView(buf.buffer);
    let off = 0;
    for (const f of fields) {
      dv.setUint32(off, f.length, false); off += 4;
      buf.set(f, off); off += f.length;
    }
    return sha256(buf);
  }

  async function importAEADKey(cipherName, rawKey) {
    if (cipherName === 'aes-256-gcm') {
      if (!subtle) throw new Error('AES-256-GCM requires native WebCrypto');
      const ck = await subtle.importKey('raw', rawKey, { name: 'AES-GCM' }, false, ['encrypt', 'decrypt']);
      return { raw: rawKey, ck };
    }
    return { raw: rawKey, ck: null };
  }

  async function createClientHello() {
    const eph = await generateX25519();
    const clientNonce = randomBytes(32);
    // Prefer hardware-accelerated native WebCrypto AES-256-GCM in Secure Contexts.
    const ciphers = subtle ? ['aes-256-gcm', 'chacha20-poly1305'] : ['chacha20-poly1305'];
    return {
      eph,
      clientNonce,
      message: {
        type: 'e2ee.hello',
        version: 2,
        ciphers,
        client_nonce: toBase64Url(clientNonce),
        client_pub: toBase64Url(eph.pub),
      },
    };
  }

  async function completeHandshake(origin, helloState, reply, serverID, deviceID) {
    if (reply.type !== 'e2ee.hello' || reply.version !== 2 || !reply.server_nonce || !reply.server_pub || !reply.server_confirm) {
      throw new Error('Invalid WTE2 server hello');
    }
    const cipherName = reply.cipher;
    if (cipherName !== 'aes-256-gcm' && cipherName !== 'chacha20-poly1305') {
      throw new Error('Unsupported E2EE cipher: ' + cipherName);
    }
    const serverNonce = fromBase64Url(reply.server_nonce);
    const serverPub = fromBase64Url(reply.server_pub);
    const serverConfirm = fromBase64Url(reply.server_confirm);
    if (serverNonce.length !== 32 || serverPub.length !== 32 || serverConfirm.length !== 32) {
      throw new Error('Invalid WTE2 handshake parameters');
    }

    const sharedSecret = await deriveX25519(helloState.eph, serverPub);
    const transcript = await buildTranscript(cipherName, serverID, deviceID, helloState.clientNonce, serverNonce, helloState.eph.pub, serverPub);
    const pskPRK = await signWithRootKey(origin, transcript);
    const material = await hkdfSha256(sharedSecret, pskPRK, INFO_KEYS, 96);
    const c2sRaw = material.slice(0, 32);
    const s2cRaw = material.slice(32, 64);
    const confirmKey = material.slice(64, 96);

    const expectedConfirm = await hmacSha256(confirmKey, transcript);
    if (!constTimeEqual(serverConfirm, expectedConfirm)) {
      throw new Error('E2EE server authentication failed');
    }

    let tx = await importAEADKey(cipherName, c2sRaw);
    let rx = await importAEADKey(cipherName, s2cRaw);
    let txSeq = 0n;
    let rxSeq = 0n;

    async function maybeRekeyTx() {
      if (txSeq > 0n && txSeq % REKEY_INTERVAL === 0n) {
        const nextRaw = await hkdfSha256(tx.raw, null, INFO_REKEY, 32);
        tx = await importAEADKey(cipherName, nextRaw);
      }
    }
    async function maybeRekeyRx() {
      if (rxSeq > 0n && rxSeq % REKEY_INTERVAL === 0n) {
        const nextRaw = await hkdfSha256(rx.raw, null, INFO_REKEY, 32);
        rx = await importAEADKey(cipherName, nextRaw);
      }
    }

    return {
      cipher: cipherName,
      label: cipherName === 'aes-256-gcm' ? 'E2EE · AES-256-GCM' : 'E2EE · ChaCha20',
      async encryptRecord(plaintext) {
        await maybeRekeyTx();
        const seq = txSeq++;
        const { nonce, aad } = nonceAndAad(seq);
        let sealed;
        if (cipherName === 'aes-256-gcm') {
          sealed = new Uint8Array(await subtle.encrypt({ name: 'AES-GCM', iv: nonce, additionalData: aad }, tx.ck, plaintext));
        } else {
          sealed = chachaSeal(tx.raw, nonce, plaintext, aad);
        }
        const frame = new Uint8Array(4 + 12 + sealed.length);
        const dv = new DataView(frame.buffer);
        dv.setUint32(0, 12 + sealed.length, false);
        frame.set(PREFIX, 4);
        dv.setBigUint64(8, seq, false);
        frame.set(sealed, 16);
        return frame;
      },
      async decryptRecord(payload) {
        if (payload.length < 28 || payload[0] !== 0x57 || payload[1] !== 0x54 || payload[2] !== 0x45 || payload[3] !== 0x32) {
          throw new Error('Invalid WTE2 record header');
        }
        const seq = new DataView(payload.buffer, payload.byteOffset + 4, 8).getBigUint64(0, false);
        if (seq !== rxSeq) throw new Error('E2EE sequence mismatch');
        await maybeRekeyRx();
        rxSeq++;
        const { nonce, aad } = nonceAndAad(seq);
        const body = payload.subarray(12);
        if (cipherName === 'aes-256-gcm') {
          return new Uint8Array(await subtle.decrypt({ name: 'AES-GCM', iv: nonce, additionalData: aad }, rx.ck, body));
        }
        return chachaOpen(rx.raw, nonce, body, aad);
      },
    };
  }

  window.WaterE2EE = {
    storeRootKey,
    hasRootKey,
    clearRootKey,
    createClientHello,
    completeHandshake,
    toBase64Url,
    fromBase64Url,
  };
})();
