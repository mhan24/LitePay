import { toast } from "../components/ui";
import type { ActionResponse, BootstrapPayload } from "./types";

const FETCH_HEADERS = { Accept: "application/json", "X-Requested-With": "fetch" };

export async function fetchPage(url: string): Promise<{ status: number; payload?: BootstrapPayload; redirect?: string }> {
  const res = await fetch(url, { method: "GET", headers: FETCH_HEADERS, cache: "no-store", credentials: "same-origin" });
  if (res.status === 401) {
    const body = (await res.json().catch(() => ({}))) as ActionResponse;
    return { status: 401, redirect: body.redirect };
  }
  if ((res.headers.get("Content-Type") || "").includes("application/json")) {
    return { status: res.status, payload: (await res.json()) as BootstrapPayload };
  }
  return { status: res.status };
}

export type FormFields = Record<string, string | string[] | boolean | undefined>;

export async function postForm(url: string, fields: FormFields): Promise<{ status: number; data: ActionResponse; payload?: BootstrapPayload }> {
  const body = new URLSearchParams();
  for (const [k, v] of Object.entries(fields)) {
    if (v === undefined || v === false) continue;
    if (v === true) body.append(k, "on");
    else if (Array.isArray(v)) v.forEach((item) => body.append(k, item));
    else body.append(k, v);
  }
  const res = await fetch(url, {
    method: "POST",
    headers: { ...FETCH_HEADERS, "Content-Type": "application/x-www-form-urlencoded" },
    credentials: "same-origin",
    body,
  });
  if ((res.headers.get("Content-Type") || "").includes("application/json")) {
    const parsed = await res.json();
    if (parsed && typeof parsed.page === "string") {
      return { status: res.status, data: { ok: res.ok }, payload: parsed as BootstrapPayload };
    }
    return { status: res.status, data: parsed as ActionResponse };
  }
  const text = await res.text().catch(() => "");
  return { status: res.status, data: { ok: res.ok, message: text || (res.ok ? "操作成功" : "请求失败") } };
}

export async function runFormAction(
  url: string,
  fields: FormFields,
  opts: { okMsg?: string; errMsg?: string; onOk?: (res: ActionResponse) => void } = {}
): Promise<boolean> {
  try {
    const { data } = await postForm(url, fields);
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
