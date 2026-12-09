// Earns the tarpit session cookie by solving a small proof-of-work
// challenge. Add it once to every page that calls the API:
//   <script src="/.well-known/tarpit/session.js" async></script>
// It fires a "tarpit:session" event on document when the cookie is set.
// window.tarpitSession is a promise that settles once the page has a
// session or the attempt is over, so code can wait before calling the API:
//   await window.tarpitSession;
(function () {
  "use strict";

  var base = "/.well-known/tarpit/";
  var K = new Uint32Array([
    0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
    0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
    0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
    0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
    0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
    0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
    0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
    0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2
  ]);
  var W = new Uint32Array(64);

  // sha256 returns the eight words of the hash of an ASCII string.
  function sha256(text) {
    var len = text.length;
    var blocks = ((len + 9 + 63) >> 6) << 6;
    var data = new Uint8Array(blocks);
    for (var i = 0; i < len; i++) data[i] = text.charCodeAt(i);
    data[len] = 0x80;
    var bitLen = len * 8;
    data[blocks - 4] = bitLen >>> 24;
    data[blocks - 3] = bitLen >>> 16;
    data[blocks - 2] = bitLen >>> 8;
    data[blocks - 1] = bitLen;

    var h = new Uint32Array([
      0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19
    ]);
    for (var off = 0; off < blocks; off += 64) {
      for (var t = 0; t < 16; t++) {
        var j = off + t * 4;
        W[t] = (data[j] << 24) | (data[j + 1] << 16) | (data[j + 2] << 8) | data[j + 3];
      }
      for (t = 16; t < 64; t++) {
        var a15 = W[t - 15], a2 = W[t - 2];
        var s0 = ((a15 >>> 7) | (a15 << 25)) ^ ((a15 >>> 18) | (a15 << 14)) ^ (a15 >>> 3);
        var s1 = ((a2 >>> 17) | (a2 << 15)) ^ ((a2 >>> 19) | (a2 << 13)) ^ (a2 >>> 10);
        W[t] = W[t - 16] + s0 + W[t - 7] + s1;
      }
      var a = h[0], b = h[1], c = h[2], d = h[3], e = h[4], f = h[5], g = h[6], k = h[7];
      for (t = 0; t < 64; t++) {
        var S1 = ((e >>> 6) | (e << 26)) ^ ((e >>> 11) | (e << 21)) ^ ((e >>> 25) | (e << 7));
        var t1 = (k + S1 + ((e & f) ^ (~e & g)) + K[t] + W[t]) | 0;
        var S0 = ((a >>> 2) | (a << 30)) ^ ((a >>> 13) | (a << 19)) ^ ((a >>> 22) | (a << 10));
        var t2 = (S0 + ((a & b) ^ (a & c) ^ (b & c))) | 0;
        k = g; g = f; f = e; e = (d + t1) | 0;
        d = c; c = b; b = a; a = (t1 + t2) | 0;
      }
      h[0] += a; h[1] += b; h[2] += c; h[3] += d;
      h[4] += e; h[5] += f; h[6] += g; h[7] += k;
    }
    return h;
  }

  function zeroBits(h) {
    var n = 0;
    for (var i = 0; i < 8; i++) {
      if (h[i] !== 0) return n + Math.clz32(h[i]);
      n += 32;
    }
    return n;
  }

  // solve tries nonces until one gives enough zero bits. It works in
  // slices of about 8 milliseconds so the page stays smooth even on a slow
  // phone, and pauses through a MessageChannel, because browsers slow
  // setTimeout to once a second in background tabs, which could make a
  // page opened in one miss its session.
  function solve(challenge, bits) {
    return new Promise(function (resolve) {
      var n = 0;
      var channel = typeof MessageChannel === "function" ? new MessageChannel() : null;
      var pause = function (next) { setTimeout(next, 0); };
      if (channel) {
        pause = function (next) {
          channel.port1.onmessage = next;
          channel.port2.postMessage(0);
        };
      }
      function done(nonce) {
        if (channel) channel.port1.close();
        resolve(nonce);
      }
      (function step() {
        var until = Date.now() + 8;
        do {
          for (var end = n + 256; n < end; n++) {
            var nonce = n.toString(36);
            if (zeroBits(sha256(challenge + ":" + nonce)) >= bits) return done(nonce);
          }
        } while (Date.now() < until);
        pause(step);
      })();
    });
  }

  function run() {
    return fetch(base + "challenge", { credentials: "same-origin", cache: "no-store" })
      .then(function (r) { return r.ok ? r.json() : {}; })
      .then(function (c) {
        if (!c.challenge) return;
        return solve(c.challenge, c.bits).then(function (nonce) {
          return fetch(base + "session", {
            method: "POST",
            credentials: "same-origin",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ challenge: c.challenge, nonce: nonce })
          });
        }).then(function (r) {
          if (r.ok) document.dispatchEvent(new Event("tarpit:session"));
        });
      })
      .catch(function () {});
  }

  if (typeof module !== "undefined") {
    module.exports = { sha256: sha256, zeroBits: zeroBits, solve: solve };
  } else {
    window.tarpitSession = run();
  }
})();
