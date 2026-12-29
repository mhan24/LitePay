import React, { useState } from "react";
import { ArrowRight, Eye, EyeOff, ShieldCheck } from "kubai-icons-react/line";
import { postForm } from "../lib/api";
import { useT } from "../lib/i18n";
import type { AdminLoginData } from "../lib/types";
import { Wordmark, Button, DisplayControls, Field, Input, Notice } from "../components/ui";

export function AdminLogin({ data, adminPath, onNavigate }: { data: AdminLoginData; adminPath: string; onNavigate: (url: string) => void }) {
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [showPass, setShowPass] = useState(false);
  const [error, setError] = useState(data.error || "");
  const [submitting, setSubmitting] = useState(false);
  const t = useT();

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!username.trim() || !password) {
      setError("请输入管理员用户名和密码");
      return;
    }
    setSubmitting(true);
    setError("");
    try {
      const res = await postForm(`${adminPath}/login`, { username: username.trim(), password, next: data.next || "" });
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
    <main className="access">
      <div className="access-theme">
        <DisplayControls />
      </div>
      <section className="access-card">
        <Wordmark />
        <h1>{data.site_name || t("consoleTitle")}</h1>
        <p className="access-subtitle">
          <ShieldCheck size={16} strokeWidth={1.85} trigger="none" />
          <span>{t("loginSubtitle")}</span>
        </p>
        <form onSubmit={handleSubmit}>
          {error && <Notice tone="danger">{error}</Notice>}
          <Field label={t("usernameLabel")} htmlFor="login-username">
            <Input
              id="login-username"
              name="username"
              autoComplete="username"
              autoFocus
              placeholder={t("usernamePlaceholder")}
              value={username}
              onChange={(e) => setUsername(e.target.value)}
            />
          </Field>
          <Field label={t("passwordLabel")} htmlFor="login-password">
            <div className="password">
              <Input
                id="login-password"
                name="password"
                type={showPass ? "text" : "password"}
                autoComplete="current-password"
                placeholder={t("passwordPlaceholder")}
                value={password}
                onChange={(e) => setPassword(e.target.value)}
              />
              <Button variant="ghost" size="icon-sm" onClick={() => setShowPass(!showPass)} aria-label={showPass ? "隐藏密码" : "显示密码"}>
                {showPass ? <EyeOff size={16} strokeWidth={1.85} /> : <Eye size={16} strokeWidth={1.85} />}
              </Button>
            </div>
          </Field>
          <Button type="submit" size="lg" loading={submitting}>
            {t("loginBtn")}
            <ArrowRight size={16} strokeWidth={1.85} trigger="auto" />
          </Button>
        </form>
      </section>
    </main>
  );
}
