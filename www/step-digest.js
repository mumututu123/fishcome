const encoder = new TextEncoder();

// Identical plain records keep their JSON field order without encoding another copy.
export function sameRecord(a, b) {
  if (Object.is(a, b)) return typeof a !== 'bigint';
  if (!a || !b || typeof a !== 'object' || typeof b !== 'object') return false;
  const array = Array.isArray(a), prototype = array ? Array.prototype : Object.prototype;
  if (array !== Array.isArray(b) || Object.getPrototypeOf(a) !== prototype || Object.getPrototypeOf(b) !== prototype ||
      array && a.length !== b.length || typeof a.toJSON === 'function' || typeof b.toJSON === 'function') return false;
  const keys = Object.keys(a), other = Object.keys(b);
  // JSON also reads non-enumerable array indices. Leave sparse or unusual
  // arrays to the caller's full comparison.
  if (keys.length !== other.length || array && keys.length !== a.length) return false;
  for (let i = 0; i < keys.length; i++) {
    const key = keys[i];
    if (key !== other[i] || array && key !== String(i) || !sameRecord(a[key], b[key])) return false;
  }
  return true;
}

export async function digestBytes(bytes) {
  const hash = await crypto.subtle.digest('SHA-256', bytes);
  return Array.from(new Uint8Array(hash), byte => byte.toString(16).padStart(2, '0')).join('');
}

export function digestJsonText(json) { return digestBytes(encoder.encode(json)); }
export function jsonDigest(value) { return digestJsonText(JSON.stringify(value)); }

export async function stepDigest(value) {
  const binary = [];
  const json = JSON.stringify(value, (_, item) => {
    if (item instanceof Map) return Array.from(item.entries());
    if (item instanceof Set) return Array.from(item);
    if (!ArrayBuffer.isView(item)) return item;
    binary.push(new Uint8Array(item.buffer, item.byteOffset, item.byteLength));
    return { binary: binary.length - 1, type: item.constructor.name, bytes: item.byteLength };
  });
  const bytes = binary.length ? await new Blob([json, ...binary]).arrayBuffer() : encoder.encode(json);
  return digestBytes(bytes);
}
