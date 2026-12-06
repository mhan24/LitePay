import type { ActionResponse, BootstrapPayload } from "./types";

const FETCH_HEADERS = {
  Accept: "application/json",
  "X-Requested-With": "fetch",
};

export async function fetchPage(url: string): Promise<{
  status: number;
  payload?: BootstrapPayload;
  redirect?: string;
}> {
  const res = await fetch(url, {
    method: "GET",
    headers: FETCH_HEADERS,
    cache: "no-store",
    credentials: "same-origin",
  });
  if (res.status === 401) {
    const body = (await res.json().catch(() => ({}))) as ActionResponse;
    return { status: 401, redirect: body.redirect };
  }
  const ct = res.headers.get("Content-Type") || "";
  if (ct.includes("application/json")) {
    const payload = (await res.json()) as BootstrapPayload;
    return { status: res.status, payload };
  }
  return { status: res.status };
}

export async function postForm(
  url: string,
  fields: Record<string, string | string[] | boolean | undefined>
): Promise<{ status: number; data: ActionResponse; payload?: BootstrapPayload }> {
  const body = new URLSearchParams();
  for (const [k, v] of Object.entries(fields)) {
    if (v === undefined || v === false) continue;
    if (v === true) {
      body.append(k, "on");
    } else if (Array.isArray(v)) {
      for (const item of v) body.append(k, item);
    } else {
      body.append(k, v);
    }
  }
  const res = await fetch(url, {
    method: "POST",
    headers: {
      ...FETCH_HEADERS,
      "Content-Type": "application/x-www-form-urlencoded",
    },
    credentials: "same-origin",
    body,
  });
  const ct = res.headers.get("Content-Type") || "";
  if (ct.includes("application/json")) {
    const parsed = await res.json();
    if (parsed && typeof parsed.page === "string") {
      return { status: res.status, data: { ok: res.ok }, payload: parsed as BootstrapPayload };
    }
    return { status: res.status, data: parsed as ActionResponse };
  }
  const text = await res.text().catch(() => "");
  return {
    status: res.status,
    data: { ok: res.ok, message: text || (res.ok ? "操作成功" : "请求失败") },
  };
}

export async function copyText(text: string): Promise<boolean> {
  if (!text) return false;
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch {
    // fallback below
  }
  try {
    const ta = document.createElement("textarea");
    ta.value = text;
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    ta.style.opacity = "0";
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
