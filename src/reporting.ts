import type { Report } from './types.ts';

interface Enterprise {
  ready(callback: () => void): void;
  execute(key: string, options: { action: string }): Promise<string>;
}
const browser = globalThis as unknown as { grecaptcha?: { enterprise?: Enterprise } };
let botScript: Promise<Enterprise> | null = null;

export interface ReportingConfig { endpoint: string; siteKey: string; }
export function reportingConfig(): ReportingConfig | null {
  const endpoint = import.meta.env.VITE_REPORT_ENDPOINT || '';
  const siteKey = import.meta.env.VITE_BOT_SITE_KEY || '';
  try {
    const url = new URL(endpoint);
    if (url.protocol !== 'https:' || url.username || url.password || url.search || url.hash || url.pathname !== '/v1/reports') return null;
    if (!/^[\w-]{20,128}$/.test(siteKey)) return null;
    return { endpoint, siteKey };
  } catch { return null; }
}

function loadBotCheck(siteKey: string): Promise<Enterprise> {
  if (botScript) return botScript;
  botScript = new Promise<Enterprise>((resolve, reject) => {
    const script = document.createElement('script');
    script.src = `https://www.google.com/recaptcha/enterprise.js?render=${encodeURIComponent(siteKey)}`;
    script.async = true;
    const timeout = window.setTimeout(() => { script.remove(); reject(new Error('Bot protection could not load. Your query has not been sent.')); }, 12_000);
    script.onerror = () => { window.clearTimeout(timeout); script.remove(); reject(new Error('Bot protection is unavailable. Your query has not been sent.')); };
    script.onload = () => {
      const enterprise = browser.grecaptcha?.enterprise;
      if (!enterprise) { window.clearTimeout(timeout); reject(new Error('Bot protection is unavailable. Your query has not been sent.')); return; }
      enterprise.ready(() => { window.clearTimeout(timeout); resolve(enterprise); });
    };
    document.head.append(script);
  }).catch(error => { botScript = null; throw error; });
  return botScript;
}

export async function botToken(config: ReportingConfig): Promise<string> {
  const enterprise = await loadBotCheck(config.siteKey);
  const token = await enterprise.execute(config.siteKey, { action: 'report_query' });
  if (!token || token.length > 16_384) throw new Error('Bot protection could not verify this report. Your query has not been sent.');
  return token;
}

export async function sendReport(config: ReportingConfig, report: Report, token: string, signal: AbortSignal, canSend: () => boolean = () => true): Promise<void> {
  signal.throwIfAborted();
  const csrfResponse = await fetch(new URL('/v1/csrf', config.endpoint), {
    method: 'GET', credentials: 'include', cache: 'no-store', referrerPolicy: 'no-referrer',
    redirect: 'error', signal,
  });
  if (!csrfResponse.ok) throw new Error('Security checks could not initialize this report. Your query has not been sent.');
  const csrf = await csrfResponse.json() as { csrfToken?: unknown };
  if (typeof csrf?.csrfToken !== 'string' || !/^[A-Za-z0-9_-]{43}$/.test(csrf.csrfToken)) {
    throw new Error('Security checks could not initialize this report. Your query has not been sent.');
  }
  signal.throwIfAborted();
  if (!canSend()) throw new DOMException('The report preview or consent changed.', 'AbortError');
  const response = await fetch(config.endpoint, {
    method: 'POST', credentials: 'include', cache: 'no-store', referrerPolicy: 'no-referrer',
    redirect: 'error', signal,
    headers: { 'Content-Type': 'application/json', 'X-Bot-Token': token, 'X-CSRF-Token': csrf.csrfToken },
    body: JSON.stringify(report),
  });
  if (response.ok) return;
  if (response.status === 429) throw new Error('Too many reports. Please try again later.');
  if (response.status === 400 || response.status === 422) throw new Error('This query is incomplete or ineligible for reporting. Keep editing it locally.');
  if (response.status === 403) throw new Error('Security checks declined this report. Local conversion is still available.');
  if (response.status === 413) throw new Error('This report is too large to share.');
  throw new Error('Reporting is unavailable. Local conversion is still available.');
}
