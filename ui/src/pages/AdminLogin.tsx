import React, { useState } from "react";
import { AlertCircle, ArrowRight, Eye, EyeOff, Lock, ShieldCheck, User } from "lucide-react";
import { postForm } from "../lib/api";
import type { AdminLoginData } from "../lib/types";
import { BrandMark, Button, Card, Input, ThemeToggle } from "../components/ui";

export function AdminLogin({
  data,
  adminPath,
  onNavigate,
}: {
  data: AdminLoginData;
  adminPath: string;
  onNavigate: (url: string) => void;
}) {
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [showPass, setShowPass] = useState(false);
  const [error, setError] = useState(data.error || "");
  const [submitting, setSubmitting] = useState(false);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!username.trim() || !password) {
      setError("请输入管理员用户名和密码");
      return;
    }
    setSubmitting(true);
    setError("");
    try {
      const res = await postForm(`${adminPath}/login`, {
        username: username.trim(),
        password,
        next: data.next || "",
      });
      if (res.data.ok) {
        const dest = res.data.redirect || data.next || adminPath;
        onNavigate(dest);
        return;
      }
      setError(res.data.message || "用户名或密码错误，请核对后重试");
    } catch {
      setError("无法连接到网关服务，请稍后重试");
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div className="ambient-canvas relative flex min-h-screen flex-col items-center justify-center px-4 py-12">
      <div className="fixed top-4 right-4 z-20">
        <ThemeToggle />
      </div>

      <div className="animate-fade-up w-full max-w-md">
        <div className="mb-7 text-center">
          <div className="mx-auto mb-3.5 inline-flex h-14 w-14 items-center justify-center rounded-2xl bg-emerald-500/12 text-emerald-600 ring-1 ring-emerald-500/20 dark:bg-emerald-500/15 dark:text-emerald-400">
            <BrandMark className="h-9 w-9" />
          </div>
          <h1 className="text-2xl font-bold tracking-tight text-slate-900 dark:text-white">
            {data.site_name || "LitePay 网关控制台"}
          </h1>
          <p className="mt-1.5 text-sm text-slate-500 dark:text-slate-400">
            登录以管理交易所收款通道、订单核销与商城回调
          </p>
        </div>

        <Card className="glass-surface p-6 sm:p-7">
          {error && (
            <div
              role="alert"
              className="mb-5 flex items-start gap-2.5 rounded-xl border border-rose-200 bg-rose-50/90 px-3.5 py-3 text-sm text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/12 dark:text-rose-200"
            >
              <AlertCircle className="mt-0.5 h-4 w-4 shrink-0" />
              <span className="leading-snug">{error}</span>
            </div>
          )}

          <form onSubmit={handleSubmit} className="space-y-4">
            <div>
              <label
                htmlFor="login-username"
                className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300"
              >
                管理员账号
              </label>
              <div className="relative">
                <User className="pointer-events-none absolute top-1/2 left-3.5 h-4 w-4 -translate-y-1/2 text-slate-400" />
                <Input
                  id="login-username"
                  name="username"
                  type="text"
                  autoComplete="username"
                  autoFocus
                  placeholder="请输入用户名"
                  value={username}
                  onChange={(e) => setUsername(e.target.value)}
                  className="h-11 pl-10"
                />
              </div>
            </div>

            <div>
              <label
                htmlFor="login-password"
                className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300"
              >
                访问密码
              </label>
              <div className="relative">
                <Lock className="pointer-events-none absolute top-1/2 left-3.5 h-4 w-4 -translate-y-1/2 text-slate-400" />
                <Input
                  id="login-password"
                  name="password"
                  type={showPass ? "text" : "password"}
                  autoComplete="current-password"
                  placeholder="请输入密码"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  className="h-11 pr-10 pl-10"
                />
                <button
                  type="button"
                  onClick={() => setShowPass((v) => !v)}
                  className="absolute top-1/2 right-3 -translate-y-1/2 rounded p-1 text-slate-400 hover:text-slate-600 dark:hover:text-slate-200 cursor-pointer"
                  aria-label={showPass ? "隐藏密码" : "显示密码"}
                >
                  {showPass ? <EyeOff className="h-4 w-4" /> : <Eye className="h-4 w-4" />}
                </button>
              </div>
            </div>

            <Button
              type="submit"
              variant="primary"
              size="lg"
              loading={submitting}
              className="mt-2 w-full"
            >
              <span>进入控制台</span>
              {!submitting && <ArrowRight className="h-4 w-4" />}
            </Button>
          </form>
        </Card>

        <div className="mt-5 flex items-center justify-center gap-1.5 text-xs text-slate-400 dark:text-slate-500">
          <ShieldCheck className="h-3.5 w-3.5 text-emerald-500" />
          <span>HttpOnly 会话签名 · CSRF 防护 · 登录限流保护</span>
        </div>
      </div>
    </div>
  );
}
