import React, { useState } from "react";
import { AlertCircle, ArrowRight, Eye, EyeOff, Lock, ShieldCheck, User } from "lucide-react";
import { postForm } from "../lib/api";
import type { AdminLoginData } from "../lib/types";
import { Button } from "../components/ui/button";
import { Card } from "../components/ui/card";
import { Input } from "../components/ui/input";
import { Label } from "../components/ui/label";
import { BrandMark, ThemeToggle } from "../components/ui/shared";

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
        onNavigate(res.data.redirect || data.next || adminPath);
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
    <div className="stripe-canvas relative flex min-h-screen flex-col items-center justify-center px-4 py-12">
      <div className="fixed top-4 right-4 z-20">
        <ThemeToggle className="h-8 w-8" />
      </div>

      <div className="animate-fade-up w-full max-w-[420px]">
        <div className="mb-7 text-center">
          <div className="mx-auto mb-3.5 inline-flex items-center justify-center">
            <BrandMark className="h-11 w-11 text-primary shadow-md shadow-primary/25 rounded-xl" />
          </div>
          <h1 className="text-2xl font-bold tracking-tight text-foreground">
            {data.site_name || "LitePay 网关控制台"}
          </h1>
          <p className="mt-1.5 text-sm text-muted-foreground">
            登录以管理交易所通道、订单核销与 BEpusdt 回调
          </p>
        </div>

        <Card className="overflow-hidden">
          <div className="stripe-mesh-bar h-1 w-full" />
          <div className="p-6 sm:p-7">
            {error && (
              <div
                role="alert"
                className="mb-5 flex items-start gap-2.5 rounded-xl border border-destructive/25 bg-[#fff0f3] px-3.5 py-3 text-xs text-[#c01034] dark:bg-rose-500/12 dark:text-rose-200"
              >
                <AlertCircle className="mt-0.5 h-4 w-4 shrink-0" />
                <span className="leading-snug">{error}</span>
              </div>
            )}

            <form onSubmit={handleSubmit} className="space-y-4">
              <div className="space-y-1.5">
                <Label htmlFor="login-username">管理员账号</Label>
                <div className="relative">
                  <User className="pointer-events-none absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2 text-muted-foreground" />
                  <Input
                    id="login-username"
                    name="username"
                    type="text"
                    autoComplete="username"
                    autoFocus
                    placeholder="请输入用户名"
                    value={username}
                    onChange={(e) => setUsername(e.target.value)}
                    className="h-10 pl-9"
                  />
                </div>
              </div>

              <div className="space-y-1.5">
                <Label htmlFor="login-password">访问密码</Label>
                <div className="relative">
                  <Lock className="pointer-events-none absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2 text-muted-foreground" />
                  <Input
                    id="login-password"
                    name="password"
                    type={showPass ? "text" : "password"}
                    autoComplete="current-password"
                    placeholder="请输入密码"
                    value={password}
                    onChange={(e) => setPassword(e.target.value)}
                    className="h-10 pr-10 pl-9"
                  />
                  <button
                    type="button"
                    onClick={() => setShowPass((v) => !v)}
                    className="absolute top-1/2 right-2.5 -translate-y-1/2 rounded p-1 text-muted-foreground hover:text-foreground cursor-pointer"
                    aria-label={showPass ? "隐藏密码" : "显示密码"}
                  >
                    {showPass ? <EyeOff className="h-4 w-4" /> : <Eye className="h-4 w-4" />}
                  </button>
                </div>
              </div>

              <Button type="submit" size="lg" loading={submitting} className="mt-2 w-full">
                <span>继续登录</span>
                {!submitting && <ArrowRight className="h-4 w-4" />}
              </Button>
            </form>
          </div>
        </Card>

        <div className="mt-5 flex items-center justify-center gap-1.5 text-xs text-muted-foreground">
          <ShieldCheck className="h-3.5 w-3.5 text-[#00b894]" />
          <span>HttpOnly 签名会话 · CSRF 校验 · 频控防护</span>
        </div>
      </div>
    </div>
  );
}
