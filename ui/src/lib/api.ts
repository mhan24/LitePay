import { toast } from "../components/ui";
import type { ActionResponse, BootstrapPayload } from "./types";

const FETCH_HEADERS = { Accept: "application/json", "X-Requested-With": "fetch" };
const GET_TIMEOUT_MS = 12000;

export async function fetchPage(url: string, signal?: AbortSignal): Promise<{ status: number; payload?: BootstrapPayload; redirect?: string }> {
  const controller = new AbortController();
  const abort = () => controller.abort();
  if (signal?.aborted) abort();
  else signal?.addEventListener("abort", abort, { once: true });
  const timeout = window.setTimeout(abort, GET_TIMEOUT_MS);
  try {
    const res = await fetch(url, { method: "GET", headers: FETCH_HEADERS, cache: "no-store", credentials: "same-origin", signal: controller.signal });
    if (res.status === 401) {
      const body = (await res.json().catch(() => ({}))) as ActionResponse;
      return { status: 401, redirect: body.redirect };
    }
    if ((res.headers.get("Content-Type") || "").includes("application/json")) {
      const payload = await res.json();
      // A rate limit or an API error can also have a JSON response.
      if (typeof payload?.page !== "string" || !payload.data) throw new Error("Invalid page response");
      return { status: res.status, payload };
    }
    return { status: res.status };
  } finally {
    window.clearTimeout(timeout);
    signal?.removeEventListener("abort", abort);
  }
}

type FormFields = Record<string, string | string[] | boolean | undefined>;

const POST_TIMEOUT_MS = 15000;

export async function postForm(url: string, fields: FormFields): Promise<{ status: number; data: ActionResponse; payload?: BootstrapPayload }> {
  const body = new URLSearchParams();
  for (const [k, v] of Object.entries(fields)) {
    if (v === undefined || v === false) continue;
    if (v === true) body.append(k, "on");
    else if (Array.isArray(v)) v.forEach((item) => body.append(k, item));
    else body.append(k, v);
  }
  const controller = new AbortController();
  const timeout = window.setTimeout(() => controller.abort(), POST_TIMEOUT_MS);
  try {
    const res = await fetch(url, {
      method: "POST",
      headers: { ...FETCH_HEADERS, "Content-Type": "application/x-www-form-urlencoded" },
      credentials: "same-origin",
      body,
      signal: controller.signal,
    });
    if ((res.headers.get("Content-Type") || "").includes("application/json")) {
      const parsed = await res.json();
      if (parsed && typeof parsed.page === "string") {
        return { status: res.status, data: { ok: res.ok }, payload: parsed as BootstrapPayload };
      }
      if (typeof parsed?.code === "number") {
        return { status: res.status, data: { ok: res.ok && parsed.code === 0, message: parsed.msg } };
      }
      return { status: res.status, data: { ...parsed, ok: res.ok && parsed?.ok === true } };
    }
    // Admin middleware can return short plain-text form errors. Proxy error
    // documents and unexpected success pages do not describe the action result.
    let message = "无法确认操作结果，请刷新页面核对";
    if (res.status >= 400 && res.status < 500 && /^text\/plain(?:;|$)/i.test(res.headers.get("Content-Type") || "")) {
      const text = (await res.text().catch(() => "")).trim();
      if (text && text.length <= 200 && !/[<>\r\n]/.test(text)) message = text;
    }
    return { status: res.status, data: { ok: false, message } };
  } finally {
    window.clearTimeout(timeout);
  }
}

export function redirectExpiredSession({ status, data }: { status: number; data: ActionResponse }): boolean {
  if (status !== 401 || !data.redirect) return false;
  window.location.replace(data.redirect);
  return true;
}

export async function runFormAction(
  url: string,
  fields: FormFields,
  opts: { okMsg?: string; errMsg?: string; onOk?: (res: ActionResponse) => void } = {}
): Promise<boolean> {
  try {
    const page = window.location.href;
    const res = await postForm(url, fields);
    if (page === window.location.href && redirectExpiredSession(res)) return false;
    const { data } = res;
    if (data.ok) {
      if (data.warn) toast.warning(data.message || opts.okMsg || "操作完成");
      else toast.success(data.message || opts.okMsg || "操作成功");
      opts.onOk?.(data);
      return true;
    }
    toast.error(data.message || opts.errMsg || "操作失败，请重试");
  } catch {
    toast.error("网络异常，请重试");
  }
  return false;
}

export async function copyText(text: string): Promise<boolean> {
  if (!text) return false;
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch { /* fallback */ }
  try {
    const ta = Object.assign(document.createElement("textarea"), { value: text, readOnly: true });
    ta.style.cssText = "position:fixed;opacity:0";
    document.body.appendChild(ta);
    ta.select();
    const ok = document.execCommand("copy");
    ta.remove();
    return ok;
  } catch {
    return false;
  }
}

export function isSafeURL(raw?: string): boolean {
  if (!raw) return false;
  try {
    const u = new URL(raw);
    return u.protocol === "http:" || u.protocol === "https:";
  } catch {
    return false;
  }
}

export function navClick(e: React.MouseEvent<HTMLAnchorElement>, href: string, onNavigate: (url: string) => void) {
  if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
  e.preventDefault();
  onNavigate(href);
}
