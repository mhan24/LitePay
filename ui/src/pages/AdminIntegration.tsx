import { useEffect, useRef, useState } from "react";
import { TriangleAlert, CircleCheck, Eye, EyeOff, Key, RotateCw, Settings, Terminal, Link2, ShieldCheck } from "kubai-icons-react/line";
import { postForm, redirectExpiredSession, runFormAction } from "../lib/api";
import { useT } from "../lib/i18n";
import type { IntegrationData } from "../lib/types";
import { Badge, Button, Card, ConfirmDialog, CopyBox, CopyButton, Input, PageHeader, Separator, toast } from "../components/ui";

const WEBHOOK_STEPS = [
  ["01", "参数排序与签名", "过滤空值及 signature 字段，按参数名 ASCII 升序拼接为 key=value&... 并直接追加 API Token，取小写 MD5。"],
  ["02", "幂等核销校验", "收到 status = 2 的回调后，先核对 signature 和订单金额。同一 order_id 只发货一次。"],
  ["03", "标准成功应答", "处理成功后，请返回 HTTP 200，正文只写纯文本 ok。否则网关会按配置的间隔重试。"],
] as const;

const DUJIAO_SETTINGS = [
  ["订单模式", "收银台（cashier）", "请选择收银台模式。默认交易模式会调用网关不支持的 create-transaction 接口，导致下单失败。"],
  ["法币", "USD", "请将默认的 CNY 改为 USD。网关只接受 USD 订单。"],
  ["网站货币", "USD", "网站货币须与订单币种一致，否则独角数卡会拒收回调。"],
] as const;

export function AdminIntegration({ data, adminPath, onRefresh }: { data: IntegrationData; adminPath: string; onRefresh: () => Promise<void> }) {
  const [token, setToken] = useState(data.token);
  const [revealing, setRevealing] = useState(false);
  const [revealPassword, setRevealPassword] = useState("");
  const [rotating, setRotating] = useState(false);
  const [confirmRotate, setConfirmRotate] = useState(false);
  const t = useT();
  const mounted = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const base = (data.base_url || window.location.origin).replace(/\/+$/, "");
  const endpoints = [
    ["网关根地址 (Base URL)", base, "填写到商城插件的 BEpusdt 接口地址"],
    ["创建交易接口", `${base}/api/v1/order/create-order`, "POST JSON · 兼容标准 BEpusdt 签名协议"],
    ["取消交易接口", `${base}/api/v1/order/cancel-transaction`, "POST JSON · 取消未核销订单并同步退款复核"],
  ] as const;

  const handleReveal = async () => {
    if (rotating || revealing) return;
    if (!revealPassword) {
      toast.warning("查看完整 Token 前需输入当前密码验证身份");
      return;
    }
    setRevealing(true);
    try {
      const res = await postForm(`${adminPath}/integration`, { csrf: data.base.csrf, current_password: revealPassword });
      if (!mounted.current || redirectExpiredSession(res)) return;
      if (res.data.ok && res.payload?.page === "admin_integration" && res.payload.data.token) {
        setRevealPassword("");
        setToken(res.payload.data.token);
        toast.warning("已显示完整 API Token，本次查看已记入安全审计日志");
      } else toast.error(res.data.message || "无法读取 API Token");
    } catch {
      if (mounted.current) toast.error("网络异常，请重试");
    } finally {
      if (mounted.current) setRevealing(false);
    }
  };

  const handleRotate = async () => {
    if (rotating || revealing) return;
    setRotating(true);
    const ok = await runFormAction(`${adminPath}/settings/token`, { csrf: data.base.csrf }, { okMsg: "已生成新 API Token", errMsg: "轮换失败" });
    if (ok) {
      setToken("");
      setRevealPassword("");
      setConfirmRotate(false);
      await onRefresh();
    }
    setRotating(false);
  };

  return (
    <div className="workspace">
      <PageHeader
        title={t("integrationTitle")}
        desc={t("integrationDesc")}
        right={
          <Badge variant="default" dot>
            BEpusdt v1 兼容
          </Badge>
        }
      />

      <div className="integration">
        <Card>
          <div className="flex items-center gap-2.5">
            <Link2 size={26} className="text-primary" />
            <div>
              <h2>{t("endpointsTitle")}</h2>
              <p className="text-xs text-muted-foreground">{t("endpointsDesc")}</p>
            </div>
          </div>
          <div className="endpoints">
            {endpoints.map(([label, value, desc]) => (
              <CopyBox key={label} label={label} value={value} desc={desc} btnVariant="outline" />
            ))}
          </div>
        </Card>

        <Card className="credential">
          <div>
            <div className="flex items-center gap-2.5">
              <Key size={26} className="text-primary" />
              <div>
                <h2>BEpusdt API Token</h2>
                <p className="text-xs text-muted-foreground">用于下单请求签名与异步回调验签</p>
              </div>
            </div>
            <div className="token">
              <div className="flex items-center justify-between text-xs text-muted-foreground">
                <span>{token ? "明文密钥（请注意防窥）" : "已脱敏显示"}</span>
                {token && <CopyButton value={token} size="xs" variant="secondary" />}
              </div>
              <div className="token-value">{token || data.token_mask}</div>
            </div>
            <div className="mt-4">
              {token ? (
                <Button variant="outline" size="sm" onClick={() => setToken("")}>
                  <EyeOff className="h-3.5 w-3.5" />
                  <span>重新隐藏</span>
                </Button>
              ) : (
                <form
                  className="reveal"
                  onSubmit={(e) => {
                    e.preventDefault();
                    handleReveal();
                  }}
                >
                  <Input
                    type="password"
                    autoComplete="current-password"
                    value={revealPassword}
                    onChange={(e) => setRevealPassword(e.target.value)}
                    placeholder="当前登录密码"
                    aria-label="当前登录密码"
                  />
                  <Button type="submit" size="sm" disabled={rotating} loading={revealing}>
                    <Eye className="h-3.5 w-3.5" />
                    <span>审计并查看完整 Token</span>
                  </Button>
                </form>
              )}
            </div>
          </div>
          <div className="mt-6">
            <Separator className="mb-5" />
            <div className="flex items-start justify-between gap-3">
              <div>
                <div className="text-xs font-semibold text-foreground">轮换 API Token</div>
                <p className="mt-1 text-xs leading-relaxed text-muted-foreground">
                  {data.can_rotate_token
                    ? "轮换后新订单需使用新 Token 签名，历史订单的回调签名仍沿用其下单时的旧密钥。"
                    : "当前生产环境未开启多版本密钥模式，暂不支持在线轮换。"}
                </p>
                {data.pending_notify_count > 0 && (
                  <div className="mt-1.5 inline-flex items-center gap-1 text-xs text-warning">
                    <TriangleAlert className="h-3 w-3" />
                    <span>当前有 {data.pending_notify_count} 笔待确认回调</span>
                  </div>
                )}
              </div>
              <Button
                variant="outline"
                size="sm"
                disabled={!data.can_rotate_token || revealing || rotating}
                onClick={() => setConfirmRotate(true)}
                className="shrink-0 border-destructive/30 text-destructive hover:bg-destructive/10 hover:text-destructive"
              >
                <RotateCw className="h-3.5 w-3.5" />
                <span>轮换密钥</span>
              </Button>
            </div>
          </div>
        </Card>

        <Card>
          <div className="flex items-center gap-2.5">
            <Settings size={26} className="text-primary" />
            <div>
              <h2>独角数卡必填设置</h2>
              <p className="text-xs text-muted-foreground">请在独角数卡的 BEpusdt 支付渠道和站点设置中核对以下三项。</p>
            </div>
          </div>
          <div className="steps">
            {DUJIAO_SETTINGS.map(([name, value, why]) => (
              <div key={name} className="info-line">
                <div className="flex items-center justify-between gap-2">
                  <h3 className="text-xs font-semibold text-foreground">{name}</h3>
                  <span className="font-mono-num text-xs font-bold text-primary">{value}</span>
                </div>
                <p className="mt-2 text-xs leading-relaxed text-muted-foreground">{why}</p>
              </div>
            ))}
          </div>
        </Card>

        <Card>
          <div className="flex items-center gap-2.5">
            <Terminal size={26} className="text-primary" />
            <div>
              <h2>回调验签与确认规范</h2>
              <p className="text-xs text-muted-foreground">商城验签并处理订单后，按以下要求回复网关，避免重复收到通知。</p>
            </div>
          </div>
          <div className="steps">
            {WEBHOOK_STEPS.map(([step, title, body]) => (
              <div key={step} className="info-line">
                <div className="flex items-center gap-2">
                  <span className="font-mono-num text-xs font-bold text-primary">{step}</span>
                  <h3 className="text-xs font-semibold text-foreground">{title}</h3>
                </div>
                <p className="mt-2 text-xs leading-relaxed text-muted-foreground">{body}</p>
              </div>
            ))}
          </div>
          <div className="mt-4 flex flex-wrap items-center gap-4 text-xs text-muted-foreground">
            <span className="inline-flex items-center gap-1.5">
              <ShieldCheck className="h-3.5 w-3.5 text-good" />
              <span>支持多通道自动选币与买家收银台切换</span>
            </span>
            <span className="inline-flex items-center gap-1.5">
              <CircleCheck className="h-3.5 w-3.5 text-good" />
              <span>默认支持 USDT / USDC 1:1 计价</span>
            </span>
          </div>
        </Card>
      </div>

      <ConfirmDialog
        open={confirmRotate}
        title="确认轮换 BEpusdt API Token？"
        description="轮换后会立即生成新密钥，请同步更新商城后台的支付插件配置，否则后续新订单会验签失败。"
        confirmLabel="确认轮换"
        danger
        loading={rotating}
        onOpenChange={setConfirmRotate}
        onConfirm={handleRotate}
      />
    </div>
  );
}
