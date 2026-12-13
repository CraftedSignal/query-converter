export function wasmResponse(response: Response, fileName: string): Response {
  if (!fileName.endsWith('.gz')) return response;
  if (!response.body) throw new Error('Empty WASM response');
  // Fetch already decodes HTTP Content-Encoding. Some static hosts serve .gz
  // files as opaque assets; only those bodies need explicit decompression.
  const decodedByHTTP = /\bgzip\b/i.test(response.headers.get('Content-Encoding') || '');
  const body = decodedByHTTP ? response.body : response.body.pipeThrough(new DecompressionStream('gzip'));
  return new Response(body, { headers: { 'Content-Type': 'application/wasm' } });
}
