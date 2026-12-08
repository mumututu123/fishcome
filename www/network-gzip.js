export async function gzip(blob) {
  return new Response(blob.stream().pipeThrough(new CompressionStream('gzip'))).arrayBuffer();
}

export async function gzipPicture(blob) {
  if (typeof Worker !== 'function') return gzip(blob);
  let worker;
  try {
    worker = new Worker(new URL('./network-gzip.js', import.meta.url), { type: 'module' });
    return await new Promise((resolve, reject) => {
      worker.onmessage = ({ data }) => data.error ? reject(new Error(data.error)) : resolve(data.bytes);
      worker.onerror = worker.onmessageerror = event => reject(new Error(event.message || '无法压缩世界合影'));
      worker.postMessage(blob);
    });
  } catch {
    return gzip(blob);
  } finally {
    worker?.terminate();
  }
}

if (typeof WorkerGlobalScope !== 'undefined' && globalThis instanceof WorkerGlobalScope) {
  globalThis.onmessage = async ({ data }) => {
    try {
      const bytes = await gzip(data);
      postMessage({ bytes }, [bytes]);
    } catch (error) { postMessage({ error: error.message }); }
  };
}
