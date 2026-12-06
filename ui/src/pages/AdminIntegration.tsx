import React, { useState } from "react";
import {
  AlertTriangle,
  CheckCircle2,
  Eye,
  EyeOff,
  KeyRound,
  Link2,
  RefreshCw,
  ShieldCheck,
  Terminal,
} from "lucide-react";
import { postForm } from "../lib/api";
import type { IntegrationData } from "../lib/types";
import {
  Badge,
  Button,
  Card,
  ConfirmModal,
  CopyButton,
  useToast,
} from "../components/ui";

export function AdminIntegration({
  data,
  adminPath,
  onPayloadUpdate,
  onRefresh,
}: {
  data: IntegrationData;
  adminPath: string;
  onPayloadUpdate: (next: IntegrationData) => void;
  onRefresh: () => void;
}) {
  const [revealing, setRevealing] = useState(false);
  const [rotating, setRotating] = useState(false);
  const [confirmRotate, setConfirmRotate] = useState(false);
  const toast = useToast();

  const base = (data.base_url || window.location.origin).replace(/\/+$/, "");
  const endpoints = [
    {
      label: "网关根地址 (Base URL)",
      value: base,
      desc: "填写到商城插件的 BEpusdt 接口地址",
    },
    {
      label: "创建交易接口",
      value: `${base}/api/v1/order/create-order`,
      desc: "POST JSON · 兼容标准 BEpusdt 签名协议",
    },
    {
      label: "取消交易接口",
      value: `${base}/api/v1/order/cancel-transaction`,
      desc: "POST JSON · 取消未核销订单并同步退款复核",
    },
  ];

  const handleReveal = async () => {
    setRevealing(true);
    try {
      const res = await postForm(`${adminPath}/integration`, {
        csrf: data.base.csrf,
      });
      if (res.payload && res.payload.page === "admin_integration") {
        onPayloadUpdate(res.payload.data as IntegrationData);
        toast.push("warn", "已显示完整 API Token，本次查看已记入安全审计日志");
      } else {
        toast.push("error", res.data.message || "无法读取 API Token");
      }
    } catch {
      toast.push("error", "网络异常，请重试");
    } finally {
      setRevealing(false);
    }
  };

  const handleHide = () => {
    onPayloadUpdate({ ...data, token: "" });
  };

  const handleRotate = async () => {
    setRotating(true);
    try {
      const res = await postForm(`${adminPath}/settings/token`, {
        csrf: data.base.csrf,
      });
      if (res.data.ok) {
        toast.push("success", res.data.message || "已生成新 API Token");
        setConfirmRotate(false);
        onRefresh();
      } else {
        toast.push("error", res.data.message || "轮换失败");
      }
    } catch {
      toast.push("error", "网络异常，请重试");
    } finally {
      setRotating(false);
    }
  };

  return (
    <div className="space-y-6">
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="text-2xl font-bold tracking-tight text-slate-900 dark:text-white">
            商城接入
          </h1>
          <p className="mt-1 text-sm text-slate-500 dark:text-slate-400">
            无缝兼容 BEpusdt 协议，直接对接独角数卡、发卡系统或自研商城
          </p>
        </div>
        <Badge tone="emerald" dot>
          BEpusdt v1 兼容
        </Badge>
      </div>

      {/* 2x2 Bento Grid */}
      <div className="grid grid-cols-1 gap-5 lg:grid-cols-2">
        {/* Card 1: API Endpoints */}
        <Card className="p-6">
          <div className="flex items-center gap-2.5">
            <span className="flex h-9 w-9 items-center justify-center rounded-xl bg-emerald-50 text-emerald-600 dark:bg-emerald-500/12 dark:text-emerald-400">
              <Link2 className="h-4 w-4" />
            </span>
            <div>
              <h2 className="text-sm font-bold text-slate-900 dark:text-white">接口端点</h2>
              <p className="text-xs text-slate-500 dark:text-slate-400">
                一键复制填写至商城支付网关配置
              </p>
            </div>
          </div>

          <div className="mt-5 space-y-3">
            {endpoints.map((ep) => (
              <div
                key={ep.label}
                className="rounded-xl border border-slate-200/80 bg-slate-50/70 p-3.5 dark:border-white/8 dark:bg-white/4"
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-semibold text-slate-700 dark:text-slate-200">
                    {ep.label}
                  </span>
                  <CopyButton value={ep.value} size="xs" variant="outline" />
                </div>
                <div className="mt-1.5 font-mono-num text-xs text-slate-900 break-all dark:text-emerald-300">
                  {ep.value}
                </div>
                <div className="mt-1 text-[11px] text-slate-400">{ep.desc}</div>
              </div>
            ))}
          </div>
        </Card>

        {/* Card 2: API Token Management */}
        <Card className="flex flex-col justify-between p-6">
          <div>
            <div className="flex items-center gap-2.5">
              <span className="flex h-9 w-9 items-center justify-center rounded-xl bg-sky-50 text-sky-600 dark:bg-sky-500/12 dark:text-sky-400">
                <KeyRound className="h-4 w-4" />
              </span>
              <div>
                <h2 className="text-sm font-bold text-slate-900 dark:text-white">
                  BEpusdt API Token
                </h2>
                <p className="text-xs text-slate-500 dark:text-slate-400">
                  用于下单请求签名与异步回调验签
                </p>
              </div>
            </div>

            <div className="mt-5 rounded-xl border border-slate-200/80 bg-slate-950 p-4 text-slate-100 dark:border-white/10">
              <div className="flex items-center justify-between text-[11px] text-slate-400">
                <span>{data.token ? "明文密钥（请注意防窥）" : "已脱敏显示"}</span>
                {data.token && (
                  <CopyButton
                    value={data.token}
                    size="xs"
                    variant="secondary"
                    className="bg-white/10 text-white hover:bg-white/20"
                  />
                )}
              </div>
              <div className="mt-2 font-mono-num text-sm tracking-wide break-all text-emerald-400">
                {data.token || data.token_mask}
              </div>
            </div>

            <div className="mt-4 flex flex-wrap items-center gap-2.5">
              {data.token ? (
                <Button variant="outline" size="sm" onClick={handleHide}>
                  <EyeOff className="h-3.5 w-3.5" />
                  <span>重新隐藏</span>
                </Button>
              ) : (
                <Button
                  variant="primary"
                  size="sm"
                  loading={revealing}
                  onClick={handleReveal}
                >
                  <Eye className="h-3.5 w-3.5" />
                  <span>审计并查看完整 Token</span>
                </Button>
              )}
            </div>
          </div>

          {/* Token Rotation Section */}
          <div className="mt-6 border-t border-slate-100 pt-5 dark:border-white/6">
            <div className="flex items-start justify-between gap-3">
              <div>
                <div className="text-xs font-semibold text-slate-800 dark:text-slate-200">
                  轮换 API Token
                </div>
                <p className="mt-1 text-[11px] leading-relaxed text-slate-500 dark:text-slate-400">
                  {data.can_rotate_token
                    ? "轮换后新订单需使用新 Token 签名，历史订单的回调签名仍沿用其下单时的旧密钥。"
                    : "当前生产环境未开启多版本密钥模式，暂不支持在线轮换。"}
                </p>
                {data.pending_notify_count > 0 && (
                  <div className="mt-1.5 inline-flex items-center gap-1 text-[11px] text-amber-600 dark:text-amber-400">
                    <AlertTriangle className="h-3 w-3" />
                    <span>当前有 {data.pending_notify_count} 笔待确认回调</span>
                  </div>
                )}
              </div>
              <Button
                variant="outline"
                size="sm"
                disabled={!data.can_rotate_token}
                onClick={() => setConfirmRotate(true)}
                className="shrink-0 border-rose-200 text-rose-600 hover:bg-rose-50 dark:border-rose-500/30 dark:text-rose-400 dark:hover:bg-rose-500/12"
              >
                <RefreshCw className="h-3.5 w-3.5" />
                <span>轮换密钥</span>
              </Button>
            </div>
          </div>
        </Card>

        {/* Card 3: Webhook & Signature Spec */}
        <Card className="p-6 lg:col-span-2">
          <div className="flex items-center gap-2.5">
            <span className="flex h-9 w-9 items-center justify-center rounded-xl bg-amber-50 text-amber-600 dark:bg-amber-500/12 dark:text-amber-400">
              <Terminal className="h-4 w-4" />
            </span>
            <div>
              <h2 className="text-sm font-bold text-slate-900 dark:text-white">
                回调验签与确认规范
              </h2>
              <p className="text-xs text-slate-500 dark:text-slate-400">
                确保商城端正确验证异步通知并返回确认字符串，避免重复投递
              </p>
            </div>
          </div>

          <div className="mt-5 grid grid-cols-1 gap-4 md:grid-cols-3">
            {[
              {
                step: "01",
                title: "参数排序与签名",
                body: "过滤空值及 signature 字段，按参数名 ASCII 升序拼接为 key=value&... 并直接追加 API Token，取小写 MD5。",
              },
              {
                step: "02",
                title: "幂等核销校验",
                body: "商城收到 status = 2 的回调后，先校验 signature 与订单金额，再按 order_id 幂等发货。",
              },
              {
                step: "03",
                title: "标准成功应答",
                body: "处理成功后必须返回 HTTP 200 且响应正文为纯文本 ok，否则网关将按退避策略自动重试。",
              },
            ].map((item) => (
              <div
                key={item.step}
                className="rounded-xl border border-slate-100 bg-slate-50/70 p-4 dark:border-white/6 dark:bg-white/3"
              >
                <div className="flex items-center gap-2">
                  <span className="font-mono-num text-xs font-bold text-emerald-600 dark:text-emerald-400">
                    {item.step}
                  </span>
                  <h3 className="text-xs font-semibold text-slate-900 dark:text-white">
                    {item.title}
                  </h3>
                </div>
                <p className="mt-2 text-xs leading-relaxed text-slate-500 dark:text-slate-400">
                  {item.body}
                </p>
              </div>
            ))}
          </div>

          <div className="mt-4 flex flex-wrap items-center gap-4 text-xs text-slate-500 dark:text-slate-400">
            <span className="inline-flex items-center gap-1.5">
              <ShieldCheck className="h-3.5 w-3.5 text-emerald-500" />
              <span>支持多通道自动选币与买家收银台切换</span>
            </span>
            <span className="inline-flex items-center gap-1.5">
              <CheckCircle2 className="h-3.5 w-3.5 text-emerald-500" />
              <span>默认支持 USDT / USDC 1:1 计价</span>
            </span>
          </div>
        </Card>
      </div>

      <ConfirmModal
        open={confirmRotate}
        title="确认轮换 BEpusdt API Token？"
        description="轮换后立即生成全新密钥，请同步更新商城后台的支付插件配置，否则后续新下单将验签失败。"
        confirmLabel="确认轮换"
        danger
        loading={rotating}
        onCancel={() => setConfirmRotate(false)}
        onConfirm={handleRotate}
      />
    </div>
  );
}
