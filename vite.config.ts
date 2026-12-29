import { defineConfig, loadEnv } from 'vite';
import { readFileSync, existsSync } from 'node:fs';
import { createHash } from 'node:crypto';
import { gzipSync } from 'node:zlib';

export default defineConfig(({ mode, command }) => {
  const env = loadEnv(mode, process.cwd(), 'VITE_');
  const assets = ['engine.wasm', 'wasm_exec.js'].map(name => {
    const path = new URL(`./public/${name}`, import.meta.url);
    const bytes = existsSync(path) ? readFileSync(path) : null;
    const hash = bytes ? createHash('sha256').update(bytes).digest('hex').slice(0, 16) : '';
    const fileName = hash ? name.endsWith('.wasm') ? name.replace('.wasm', `.${hash}.wasm.gz`) : name.replace('.js', `.${hash}.js`) : name;
    return { name, path, fileName };
  });
  let reportOrigin = '';
  try { const url = new URL(env.VITE_REPORT_ENDPOINT); if (url.protocol === 'https:') reportOrigin = url.origin; } catch { /* Reporting remains disabled. */ }
  const policy = [
    "default-src 'none'", "base-uri 'none'", "object-src 'none'", "form-action 'none'",
    "script-src 'self' 'wasm-unsafe-eval' https://www.google.com/recaptcha/ https://www.gstatic.com/recaptcha/",
    "style-src 'self'", "font-src 'self'", "img-src 'self' data:", "worker-src 'self'",
    `connect-src 'self' ${reportOrigin} https://www.google.com/recaptcha/ https://recaptchaenterprise.googleapis.com`,
    "frame-src https://www.google.com/recaptcha/ https://recaptcha.google.com/recaptcha/",
    'upgrade-insecure-requests',
  ].join('; ');
  return {
    base: env.VITE_BASE_PATH || './',
    publicDir: false,
    build: { target: 'es2022', sourcemap: false, assetsInlineLimit: 0 },
    define: {
      __ENGINE_FILE__: JSON.stringify(assets[0].fileName),
      __RUNTIME_FILE__: JSON.stringify(assets[1].fileName),
    },
    plugins: [{
      name: 'local-wasm-and-policy',
      transformIndexHtml(html) {
        return html.replace('__CONTENT_SECURITY_POLICY__', command === 'build' ? policy : "default-src 'self'; script-src 'self' 'wasm-unsafe-eval' https://www.google.com https://www.gstatic.com; style-src 'self' 'unsafe-inline'; connect-src 'self' ws://127.0.0.1:* https:; frame-src https://www.google.com https://recaptcha.google.com; object-src 'none'; base-uri 'none'");
      },
      configureServer(server) {
        server.middlewares.use((request, response, next) => {
          const path = new URL(request.url || '/', 'http://localhost').pathname;
          const asset = assets.find(item => path.endsWith(`/${item.fileName}`));
          if (!asset || !existsSync(asset.path)) return next();
          const compressed = asset.fileName.endsWith('.gz');
          response.setHeader('Content-Type', compressed ? 'application/gzip' : asset.name.endsWith('wasm') ? 'application/wasm' : 'text/javascript');
          response.setHeader('X-Content-Type-Options', 'nosniff');
          const bytes = readFileSync(asset.path);
          response.end(compressed ? gzipSync(bytes, { level: 9 }) : bytes);
        });
      },
      async generateBundle() {
        const { gzipAsync } = await import('@gfx/zopfli');
        for (const asset of assets) {
          const bytes = readFileSync(asset.path);
          this.emitFile({ type: 'asset', fileName: asset.fileName, source: asset.fileName.endsWith('.gz') ? await gzipAsync(bytes, { numiterations: 2, blocksplitting: true, blocksplittingmax: 15 }) : bytes });
        }
        for (const font of ['inter', 'space-grotesk']) {
          const path = new URL(`./src/fonts/${font}-LICENSE.txt`, import.meta.url);
          if (existsSync(path)) this.emitFile({ type: 'asset', fileName: `licenses/${font}.txt`, source: readFileSync(path) });
        }
      },
    }],
  };
});
