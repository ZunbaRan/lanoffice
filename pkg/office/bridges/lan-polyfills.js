// Polyfills required when serving modern SPAs (GenOffice) over plain HTTP LAN IPs (non-secure context)
(function () {
  'use strict';
  try {
    if (typeof window.crypto === 'undefined') {
      window.crypto = {};
    }
    if (typeof window.crypto.randomUUID !== 'function') {
      const randomUUID = function () {
        const bytes = new Uint8Array(16);
        if (typeof window.crypto.getRandomValues === 'function') {
          window.crypto.getRandomValues(bytes);
        } else {
          for (let i = 0; i < 16; i++) bytes[i] = (Math.random() * 256) | 0;
        }
        bytes[6] = (bytes[6] & 0x0f) | 0x40;
        bytes[8] = (bytes[8] & 0x3f) | 0x80;
        const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
        return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
      };
      try {
        window.crypto.randomUUID = randomUUID;
      } catch (_) {
        Object.defineProperty(window.crypto, 'randomUUID', { value: randomUUID, configurable: true });
      }
    }
  } catch (_) {}
})();
