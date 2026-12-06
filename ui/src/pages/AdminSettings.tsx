import React, { useEffect, useState } from "react";
import {
  ArrowDown,
  ArrowUp,
  Bell,
  CheckCircle2,
  CreditCard,
  KeyRound,
  Save,
  ShieldCheck,
  SlidersHorizontal,
  Trash2,
  UserCog,
} from "lucide-react";
import { postForm } from "../lib/api";
import type { ProviderSettingCard, SettingsData } from "../lib/types";
import { Badge, Button, Card, ConfirmModal, Input, cn, useToast } from "../components/ui";

type SettingsSection =
  | "binance"
  | "okx"
  | "bybit"
  | "bitget"
  | "checkout"
  | "orders"
  | "merchant"
  | "account";

function initialSectionFromURL(): SettingsSection {
  const view = new URLSearchParams(window.location.search).get("view");
  const valid: SettingsSection[] = [
    "binance",
    "okx",
    "bybit",
    "bitget",
    "checkout",
    "orders",
    "merchant",
    "account",
  ];
  if (view && valid.includes(view as SettingsSection)) {
    return view as SettingsSection;
  }
  return "binance";
}

export function AdminSettings({
  data,
  adminPath,
  onNavigate,
  onRefresh,
}: {
  data: SettingsData;
  adminPath: string;
  onNavigate: (url: string) => void;
  onRefresh: () => void;
}) {
  const [section, setSection] = useState<SettingsSection>(initialSectionFromURL);
  const toast = useToast();

  // Sync ?view= if URL changes
  useEffect(() => {
    setSection(initialSectionFromURL());
  }, [data]);

  const switchSection = (next: SettingsSection) => {
    setSection(next);
    const url = `${adminPath}/settings?view=${next}`;
    window.history.replaceState(null, "", url);
  };

  const activeProviderCard = data.provider_cards.find((p) => p.key === section);

  return (
    <div className="space-y-6">
      {/* Header */}
      <div className="flex flex-wrap items-end justify-between gap-4">
        <div>
          <h1 className="text-2xl font-bold tracking-tight text-slate-900 dark:text-white">
            支付配置
          </h1>
          <p className="mt-1 text-sm text-slate-500 dark:text-slate-400">
            分组管理各交易所只读密钥、收银台展示、尾差规则、回调策略与管理员入口
          </p>
        </div>
        <div className="flex items-center gap-2 text-xs text-slate-500 dark:text-slate-400">
          <Badge tone={data.collection_on ? "emerald" : "amber"} dot>
            {data.collection_on ? "收款已开启" : "尚未启用通道"}
          </Badge>
          {data.has_saved && (
            <span className="font-mono-num">上次保存：{data.updated_at}</span>
          )}
        </div>
      </div>

      {/* 2-Column Settings Layout */}
      <div className="grid grid-cols-1 gap-6 lg:grid-cols-12">
        {/* Left Vertical Section Menu */}
        <aside className="lg:col-span-3">
          <Card className="p-2.5 space-y-4">
            <div>
              <div className="px-2.5 pt-1 pb-1.5 text-[11px] font-semibold tracking-wider text-slate-400 uppercase">
                交易所通道
              </div>
              <div className="space-y-1">
                {data.provider_cards.map((p) => {
                  const active = section === p.key;
                  const isOKX = p.key === "okx";
                  return (
                    <button
                      key={p.key}
                      type="button"
                      onClick={() => switchSection(p.key as SettingsSection)}
                      className={cn(
                        "flex w-full items-center justify-between rounded-xl px-2.5 py-2 text-left text-sm font-medium transition cursor-pointer",
                        active
                          ? "bg-emerald-50 text-emerald-900 ring-1 ring-emerald-600/20 dark:bg-emerald-500/15 dark:text-emerald-200 dark:ring-emerald-400/25"
                          : "text-slate-600 hover:bg-slate-100/80 hover:text-slate-900 dark:text-slate-300 dark:hover:bg-white/6 dark:hover:text-white"
                      )}
                    >
                      <span className="flex items-center gap-2.5 min-w-0">
                        <img
                          src={p.logo}
                          alt={p.name}
                          className={cn("h-5 w-5 shrink-0 object-contain", isOKX && "brand-invert-dark")}
                        />
                        <span className="truncate">{p.display_name}</span>
                      </span>
                      <span
                        className={cn(
                          "h-2 w-2 shrink-0 rounded-full",
                          p.enabled
                            ? "bg-emerald-500 shadow-xs shadow-emerald-500/50"
                            : "bg-slate-300 dark:bg-slate-600"
                        )}
                        title={p.enabled ? "已启用" : "未启用"}
                      />
                    </button>
                  );
                })}
              </div>
            </div>

            <div className="border-t border-slate-100 pt-3 dark:border-white/6">
              <div className="px-2.5 pb-1.5 text-[11px] font-semibold tracking-wider text-slate-400 uppercase">
                网关与安全
              </div>
              <div className="space-y-1">
                {[
                  { key: "checkout", label: "收银台展示", icon: CreditCard },
                  { key: "orders", label: "订单与尾差规则", icon: SlidersHorizontal },
                  { key: "merchant", label: "商户回调策略", icon: Bell },
                  { key: "account", label: "管理员与入口", icon: UserCog },
                ].map((item) => {
                  const active = section === item.key;
                  const Icon = item.icon;
                  return (
                    <button
                      key={item.key}
                      type="button"
                      onClick={() => switchSection(item.key as SettingsSection)}
                      className={cn(
                        "flex w-full items-center gap-2.5 rounded-xl px-2.5 py-2 text-left text-sm font-medium transition cursor-pointer",
                        active
                          ? "bg-emerald-50 text-emerald-900 ring-1 ring-emerald-600/20 dark:bg-emerald-500/15 dark:text-emerald-200 dark:ring-emerald-400/25"
                          : "text-slate-600 hover:bg-slate-100/80 hover:text-slate-900 dark:text-slate-300 dark:hover:bg-white/6 dark:hover:text-white"
                      )}
                    >
                      <Icon className="h-4 w-4 shrink-0 opacity-75" />
                      <span>{item.label}</span>
                    </button>
                  );
                })}
              </div>
            </div>
          </Card>
        </aside>

        {/* Right Detail Form Area */}
        <div className="lg:col-span-9">
          {activeProviderCard && (
            <ProviderSettingsPanel
              key={activeProviderCard.key}
              card={activeProviderCard}
              knownCurrencies={data.known_currencies}
              csrf={data.base.csrf}
              adminPath={adminPath}
              onSaved={onRefresh}
              toast={toast}
            />
          )}

          {section === "checkout" && (
            <CheckoutSettingsPanel
              data={data}
              adminPath={adminPath}
              onSaved={onRefresh}
              toast={toast}
            />
          )}

          {section === "orders" && (
            <OrdersRulePanel
              data={data}
              adminPath={adminPath}
              onSaved={onRefresh}
              toast={toast}
            />
          )}

          {section === "merchant" && (
            <MerchantCallbackPanel
              data={data}
              adminPath={adminPath}
              onNavigate={onNavigate}
              onSaved={onRefresh}
              toast={toast}
            />
          )}

          {section === "account" && (
            <AccountAndSitePanel data={data} adminPath={adminPath} toast={toast} />
          )}
        </div>
      </div>
    </div>
  );
}

/* ---- 1. Exchange Provider Panel ---- */
function ProviderSettingsPanel({
  card,
  knownCurrencies,
  csrf,
  adminPath,
  onSaved,
  toast,
}: {
  card: ProviderSettingCard;
  knownCurrencies: string[];
  csrf: string;
  adminPath: string;
  onSaved: () => void;
  toast: ReturnType<typeof useToast>;
}) {
  const [uid, setUid] = useState(card.uid || "");
  const [currencies, setCurrencies] = useState<string[]>(card.currencies || []);
  const [apiKey, setApiKey] = useState("");
  const [apiSecret, setApiSecret] = useState("");
  const [passphrase, setPassphrase] = useState("");
  const [pollInterval, setPollInterval] = useState(String(card.poll_interval || 5));
  const [lookback, setLookback] = useState(String(card.lookback_buffer || 5));
  const [registerURL, setRegisterURL] = useState(card.register_url || "");
  const [saving, setSaving] = useState<"save" | "verify" | "clear" | null>(null);
  const [confirmClear, setConfirmClear] = useState(false);

  const toggleCurrency = (cur: string) => {
    setCurrencies((prev) =>
      prev.includes(cur) ? prev.filter((c) => c !== cur) : [...prev, cur]
    );
  };

  const submitProvider = async (mode: "save" | "verify" | "clear") => {
    setSaving(mode);
    const scope = card.key;
    try {
      const fields: Record<string, string | string[] | boolean | undefined> = {
        csrf,
        settings_scope: scope,
      };
      if (mode === "clear") {
        fields.clear_section = true;
      } else {
        fields[`${scope}_uid`] = uid.trim();
        fields[`${scope}_currencies`] = currencies;
        fields[`${scope}_api_key`] = apiKey.trim();
        fields[`${scope}_api_secret`] = apiSecret.trim();
        if (card.requires_passphrase) {
          fields[`${scope}_passphrase`] = passphrase.trim();
        }
        fields[`${scope}_poll_interval`] = pollInterval.trim();
        fields[`${scope}_lookback`] = lookback.trim();
        fields[`${scope}_register_url`] = registerURL.trim();
        if (mode === "verify") {
          fields.verify_accounts = true;
        }
      }
      const res = await postForm(`${adminPath}/settings`, fields);
      if (res.data.ok) {
        toast.push(res.data.warn ? "warn" : "success", res.data.message || "已保存配置");
        setApiKey("");
        setApiSecret("");
        setPassphrase("");
        setConfirmClear(false);
        onSaved();
      } else {
        toast.push("error", res.data.message || "保存失败");
      }
    } catch {
      toast.push("error", "网络异常，请重试");
    } finally {
      setSaving(null);
    }
  };

  const isOKX = card.key === "okx";

  return (
    <Card className="p-6 space-y-6">
      {/* Header */}
      <div className="flex flex-wrap items-start justify-between gap-4 border-b border-slate-100 pb-5 dark:border-white/6">
        <div className="flex items-center gap-3.5">
          <div className="flex h-12 w-12 items-center justify-center rounded-2xl bg-slate-100 p-2.5 dark:bg-white/8">
            <img
              src={card.logo}
              alt={card.name}
              className={cn("h-7 w-7 object-contain", isOKX && "brand-invert-dark")}
            />
          </div>
          <div>
            <div className="flex items-center gap-2">
              <h2 className="text-lg font-bold text-slate-900 dark:text-white">
                {card.display_name}
              </h2>
              <Badge tone={card.enabled ? "emerald" : "neutral"} dot>
                {card.enabled ? "已启用" : "未启用"}
              </Badge>
            </div>
            <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
              {card.description}
            </p>
          </div>
        </div>
        <Button
          variant="ghost"
          size="xs"
          className="text-rose-600 hover:bg-rose-50 hover:text-rose-700 dark:text-rose-400 dark:hover:bg-rose-500/12"
          onClick={() => setConfirmClear(true)}
        >
          <Trash2 className="h-3.5 w-3.5" />
          清空本平台
        </Button>
      </div>

      {/* Form Fields */}
      <div className="grid grid-cols-1 gap-5 sm:grid-cols-2">
        <div>
          <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
            收款 UID
          </label>
          <Input
            value={uid}
            onChange={(e) => setUid(e.target.value)}
            placeholder="交易所主账号 UID"
            className="font-mono-num"
          />
          <p className="mt-1 text-[11px] text-slate-400">
            展示在收银台供买家执行站内 0 手续费转账
          </p>
        </div>

        <div>
          <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
            收款币种
          </label>
          <div className="flex items-center gap-2.5 pt-0.5">
            {knownCurrencies.map((cur) => {
              const checked = currencies.includes(cur);
              return (
                <button
                  key={cur}
                  type="button"
                  onClick={() => toggleCurrency(cur)}
                  className={cn(
                    "flex h-10 flex-1 items-center justify-center gap-2 rounded-xl border text-xs font-semibold transition cursor-pointer",
                    checked
                      ? "border-emerald-500 bg-emerald-50/90 text-emerald-800 shadow-2xs dark:border-emerald-400/60 dark:bg-emerald-500/15 dark:text-emerald-200"
                      : "border-slate-200 bg-white text-slate-500 hover:border-slate-300 dark:border-white/10 dark:bg-white/4 dark:text-slate-400"
                  )}
                >
                  {checked && <CheckCircle2 className="h-3.5 w-3.5" />}
                  <span>{cur}</span>
                </button>
              );
            })}
          </div>
          <p className="mt-1 text-[11px] text-slate-400">
            仅开启实际可核销的稳定币种类
          </p>
        </div>

        <div>
          <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
            只读 API Key
          </label>
          <Input
            type="password"
            autoComplete="new-password"
            value={apiKey}
            onChange={(e) => setApiKey(e.target.value)}
            placeholder={`当前：${card.api_key_mask}（留空保持不变）`}
          />
        </div>

        <div>
          <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
            API Secret
          </label>
          <Input
            type="password"
            autoComplete="new-password"
            value={apiSecret}
            onChange={(e) => setApiSecret(e.target.value)}
            placeholder={card.has_secret ? "已加密保存（留空保持不变）" : "请输入 API Secret"}
          />
        </div>

        {card.requires_passphrase && (
          <div className="sm:col-span-2">
            <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
              API Passphrase（口令）
            </label>
            <Input
              type="password"
              autoComplete="new-password"
              value={passphrase}
              onChange={(e) => setPassphrase(e.target.value)}
              placeholder={
                card.has_passphrase ? "已加密保存（留空保持不变）" : "请输入创建 API 时设置的口令"
              }
            />
          </div>
        )}

        <div>
          <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
            轮询间隔（秒）
          </label>
          <Input
            type="number"
            min={2}
            max={60}
            value={pollInterval}
            onChange={(e) => setPollInterval(e.target.value)}
            className="font-mono-num"
          />
          <p className="mt-1 text-[11px] text-slate-400">范围 2 – 60 秒，建议 5 秒</p>
        </div>

        <div>
          <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
            回看窗口（分钟）
          </label>
          <Input
            type="number"
            min={1}
            max={60}
            value={lookback}
            onChange={(e) => setLookback(e.target.value)}
            className="font-mono-num"
          />
          <p className="mt-1 text-[11px] text-slate-400">防止网络抖动漏单，建议 5 分钟</p>
        </div>

        <div className="sm:col-span-2">
          <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
            注册邀请链接（选填）
          </label>
          <Input
            type="url"
            value={registerURL}
            onChange={(e) => setRegisterURL(e.target.value)}
            placeholder={card.register_placeholder}
          />
          <p className="mt-1 text-[11px] text-slate-400">
            填写后在收银台展示「还没有账号？去注册」引导链接
          </p>
        </div>
      </div>

      {/* Actions */}
      <div className="flex flex-wrap items-center justify-end gap-2.5 border-t border-slate-100 pt-5 dark:border-white/6">
        <Button
          variant="outline"
          loading={saving === "save"}
          disabled={saving !== null}
          onClick={() => submitProvider("save")}
        >
          <Save className="h-4 w-4" />
          <span>{card.save_label}</span>
        </Button>
        <Button
          variant="primary"
          loading={saving === "verify"}
          disabled={saving !== null}
          onClick={() => submitProvider("verify")}
        >
          <ShieldCheck className="h-4 w-4" />
          <span>{card.verify_label}</span>
        </Button>
      </div>

      <ConfirmModal
        open={confirmClear}
        title={`清空 ${card.display_name} 配置？`}
        description="将清空该平台的 UID、已加密 API 密钥、币种与注册链接，并停止对该平台的到账轮询。"
        confirmLabel="确认清空"
        danger
        loading={saving === "clear"}
        onCancel={() => setConfirmClear(false)}
        onConfirm={() => submitProvider("clear")}
      />
    </Card>
  );
}

/* ---- 2. Checkout Settings Panel ---- */
function CheckoutSettingsPanel({
  data,
  adminPath,
  onSaved,
  toast,
}: {
  data: SettingsData;
  adminPath: string;
  onSaved: () => void;
  toast: ReturnType<typeof useToast>;
}) {
  const [note, setNote] = useState(data.checkout_note || "");
  const [order, setOrder] = useState<string[]>(data.provider_order || []);
  const [saving, setSaving] = useState(false);

  const move = (idx: number, delta: number) => {
    const next = idx + delta;
    if (next < 0 || next >= order.length) return;
    const copy = [...order];
    [copy[idx], copy[next]] = [copy[next], copy[idx]];
    setOrder(copy);
  };

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    setSaving(true);
    try {
      const res = await postForm(`${adminPath}/settings`, {
        csrf: data.base.csrf,
        settings_scope: "checkout",
        checkout_note: note,
        provider_order: order.join(","),
      });
      if (res.data.ok) {
        toast.push("success", res.data.message || "收银台配置已保存");
        onSaved();
      } else {
        toast.push("error", res.data.message || "保存失败");
      }
    } catch {
      toast.push("error", "网络异常，请重试");
    } finally {
      setSaving(false);
    }
  };

  return (
    <Card className="p-6">
      <form onSubmit={handleSave} className="space-y-6">
        <div className="border-b border-slate-100 pb-4 dark:border-white/6">
          <h2 className="text-lg font-bold text-slate-900 dark:text-white">收银台展示</h2>
          <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
            自定义买家收银台的付款提示文案以及交易所排列顺序
          </p>
        </div>

        <div>
          <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
            收银台转账提示语
          </label>
          <textarea
            rows={3}
            value={note}
            onChange={(e) => setNote(e.target.value)}
            placeholder="例如：请务必使用站内转账，并按精确金额（含小数）支付，0 手续费秒到账。"
            className="w-full rounded-xl border border-slate-200 bg-white p-3 text-sm text-slate-900 placeholder:text-slate-400 focus:border-emerald-500 focus:outline-none focus:ring-3 focus:ring-emerald-500/15 dark:border-white/12 dark:bg-white/4 dark:text-slate-100"
          />
        </div>

        <div>
          <label className="mb-2 block text-xs font-semibold text-slate-700 dark:text-slate-300">
            交易所展示顺序
          </label>
          <div className="space-y-2">
            {order.map((key, idx) => (
              <div
                key={key}
                className="flex items-center justify-between rounded-xl border border-slate-200/80 bg-slate-50/70 px-3.5 py-2.5 dark:border-white/8 dark:bg-white/4"
              >
                <div className="flex items-center gap-3">
                  <span className="flex h-6 w-6 items-center justify-center rounded-md bg-slate-200/80 font-mono-num text-xs font-semibold text-slate-600 dark:bg-white/10 dark:text-slate-300">
                    {idx + 1}
                  </span>
                  {data.provider_logos[key] && (
                    <img
                      src={data.provider_logos[key]}
                      alt={key}
                      className={cn(
                        "h-5 w-5 object-contain",
                        key === "okx" && "brand-invert-dark"
                      )}
                    />
                  )}
                  <span className="text-sm font-semibold text-slate-800 dark:text-slate-100">
                    {data.provider_names[key] || key}
                  </span>
                </div>
                <div className="flex items-center gap-1">
                  <Button
                    type="button"
                    variant="outline"
                    size="xs"
                    disabled={idx === 0}
                    onClick={() => move(idx, -1)}
                    aria-label="上移"
                  >
                    <ArrowUp className="h-3.5 w-3.5" />
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    size="xs"
                    disabled={idx === order.length - 1}
                    onClick={() => move(idx, 1)}
                    aria-label="下移"
                  >
                    <ArrowDown className="h-3.5 w-3.5" />
                  </Button>
                </div>
              </div>
            ))}
          </div>
        </div>

        <div className="flex justify-end border-t border-slate-100 pt-4 dark:border-white/6">
          <Button type="submit" variant="primary" loading={saving}>
            <Save className="h-4 w-4" />
            <span>保存收银台设置</span>
          </Button>
        </div>
      </form>
    </Card>
  );
}

/* ---- 3. Orders Rule Panel ---- */
function OrdersRulePanel({
  data,
  adminPath,
  onSaved,
  toast,
}: {
  data: SettingsData;
  adminPath: string;
  onSaved: () => void;
  toast: ReturnType<typeof useToast>;
}) {
  const [expireMin, setExpireMin] = useState(String(data.order.expire_minutes));
  const [amountStep, setAmountStep] = useState(data.order.amount_step);
  const [maxOffset, setMaxOffset] = useState(String(data.order.max_offset));
  const [minAmount, setMinAmount] = useState(data.order.min_amount);
  const [slotGrace, setSlotGrace] = useState(String(data.order.slot_grace_seconds));
  const [precision, setPrecision] = useState(String(data.order.amount_precision));
  const [saving, setSaving] = useState(false);

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    setSaving(true);
    try {
      const res = await postForm(`${adminPath}/settings`, {
        csrf: data.base.csrf,
        settings_scope: "orders",
        order_expire_minutes: expireMin,
        order_amount_step: amountStep,
        order_max_offset: maxOffset,
        order_min_amount: minAmount,
        order_slot_grace: slotGrace,
        order_amount_precision: precision,
      });
      if (res.data.ok) {
        toast.push("success", res.data.message || "订单规则已保存");
        onSaved();
      } else {
        toast.push("error", res.data.message || "保存失败");
      }
    } catch {
      toast.push("error", "网络异常，请重试");
    } finally {
      setSaving(false);
    }
  };

  return (
    <Card className="p-6">
      <form onSubmit={handleSave} className="space-y-6">
        <div className="border-b border-slate-100 pb-4 dark:border-white/6">
          <h2 className="text-lg font-bold text-slate-900 dark:text-white">订单与尾差规则</h2>
          <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
            通过唯一尾差金额区分并发订单，调整仅对新创建的订单生效
          </p>
        </div>

        <div className="grid grid-cols-1 gap-5 sm:grid-cols-2">
          <div>
            <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
              订单有效期（分钟）
            </label>
            <Input
              type="number"
              min={1}
              max={1440}
              value={expireMin}
              onChange={(e) => setExpireMin(e.target.value)}
              className="font-mono-num"
            />
          </div>
          <div>
            <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
              金额尾差步长
            </label>
            <Input
              value={amountStep}
              onChange={(e) => setAmountStep(e.target.value)}
              className="font-mono-num"
            />
            <p className="mt-1 text-[11px] text-slate-400">推荐 0.01，同金额并发时自动递增</p>
          </div>
          <div>
            <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
              最大尾差档位
            </label>
            <Input
              type="number"
              min={1}
              max={900}
              value={maxOffset}
              onChange={(e) => setMaxOffset(e.target.value)}
              className="font-mono-num"
            />
          </div>
          <div>
            <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
              最低应付金额
            </label>
            <Input
              value={minAmount}
              onChange={(e) => setMinAmount(e.target.value)}
              className="font-mono-num"
            />
          </div>
          <div>
            <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
              过期宽限期（秒）
            </label>
            <Input
              type="number"
              min={0}
              max={3600}
              value={slotGrace}
              onChange={(e) => setSlotGrace(e.target.value)}
              className="font-mono-num"
            />
            <p className="mt-1 text-[11px] text-slate-400">
              订单到期后保留尾差槽位的冷却时间
            </p>
          </div>
          <div>
            <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
              应付金额小数位
            </label>
            <Input
              type="number"
              min={2}
              max={6}
              value={precision}
              onChange={(e) => setPrecision(e.target.value)}
              className="font-mono-num"
            />
          </div>
        </div>

        <div className="flex justify-end border-t border-slate-100 pt-4 dark:border-white/6">
          <Button type="submit" variant="primary" loading={saving}>
            <Save className="h-4 w-4" />
            <span>保存订单规则</span>
          </Button>
        </div>
      </form>
    </Card>
  );
}

/* ---- 4. Merchant Callback Panel ---- */
function MerchantCallbackPanel({
  data,
  adminPath,
  onNavigate,
  onSaved,
  toast,
}: {
  data: SettingsData;
  adminPath: string;
  onNavigate: (url: string) => void;
  onSaved: () => void;
  toast: ReturnType<typeof useToast>;
}) {
  const [reselect, setReselect] = useState(data.bepusdt_reselect);
  const [delays, setDelays] = useState(data.notify.retry_delays);
  const [maxAttempts, setMaxAttempts] = useState(String(data.notify.max_attempts));
  const [timeoutSec, setTimeoutSec] = useState(String(data.notify.timeout_seconds));
  const [saving, setSaving] = useState(false);

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    setSaving(true);
    try {
      const res = await postForm(`${adminPath}/settings`, {
        csrf: data.base.csrf,
        settings_scope: "merchant",
        bepusdt_reselect: reselect,
        notify_retry_delays: delays,
        notify_max_attempts: maxAttempts,
        notify_timeout: timeoutSec,
      });
      if (res.data.ok) {
        toast.push("success", res.data.message || "回调策略已保存");
        onSaved();
      } else {
        toast.push("error", res.data.message || "保存失败");
      }
    } catch {
      toast.push("error", "网络异常，请重试");
    } finally {
      setSaving(false);
    }
  };

  return (
    <Card className="p-6">
      <form onSubmit={handleSave} className="space-y-6">
        <div className="flex flex-wrap items-start justify-between gap-3 border-b border-slate-100 pb-4 dark:border-white/6">
          <div>
            <h2 className="text-lg font-bold text-slate-900 dark:text-white">商户回调与接入</h2>
            <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
              配置 BEpusdt 下单重选权限以及回调通知的重试退避策略
            </p>
          </div>
          <Button
            type="button"
            variant="outline"
            size="xs"
            onClick={() => onNavigate(`${adminPath}/integration`)}
          >
            <KeyRound className="h-3.5 w-3.5" />
            <span>管理 API Token</span>
          </Button>
        </div>

        <label className="flex cursor-pointer items-start gap-3 rounded-xl border border-slate-200/80 bg-slate-50/70 p-4 dark:border-white/8 dark:bg-white/4">
          <input
            type="checkbox"
            checked={reselect}
            onChange={(e) => setReselect(e.target.checked)}
            className="mt-0.5 h-4 w-4 rounded border-slate-300 text-emerald-600 focus:ring-emerald-500"
          />
          <div>
            <div className="text-sm font-semibold text-slate-900 dark:text-white">
              允许买家在收银台切换交易所与币种
            </div>
            <p className="mt-0.5 text-xs text-slate-500 dark:text-slate-400">
              开启后，即使商户下单时指定了默认币种，买家仍可在收银台自由切换到其他已启用通道。
            </p>
          </div>
        </label>

        <div className="grid grid-cols-1 gap-5 sm:grid-cols-3">
          <div className="sm:col-span-3">
            <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
              重试间隔序列（秒，逗号分隔）
            </label>
            <Input
              value={delays}
              onChange={(e) => setDelays(e.target.value)}
              placeholder="例如：5,15,60,300,900"
              className="font-mono-num"
            />
          </div>
          <div>
            <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
              最多尝试次数
            </label>
            <Input
              type="number"
              min={1}
              max={10}
              value={maxAttempts}
              onChange={(e) => setMaxAttempts(e.target.value)}
              className="font-mono-num"
            />
          </div>
          <div>
            <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
              单次超时（秒）
            </label>
            <Input
              type="number"
              min={3}
              max={60}
              value={timeoutSec}
              onChange={(e) => setTimeoutSec(e.target.value)}
              className="font-mono-num"
            />
          </div>
          <div>
            <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
              当前 API Token
            </label>
            <div className="flex h-10 items-center rounded-lg border border-slate-200/80 bg-slate-50 px-3 font-mono-num text-xs text-slate-500 dark:border-white/8 dark:bg-white/4 dark:text-slate-400">
              {data.bepusdt_key_mask}
            </div>
          </div>
        </div>

        <div className="flex justify-end border-t border-slate-100 pt-4 dark:border-white/6">
          <Button type="submit" variant="primary" loading={saving}>
            <Save className="h-4 w-4" />
            <span>保存回调策略</span>
          </Button>
        </div>
      </form>
    </Card>
  );
}

/* ---- 5. Admin Account & Site Entry Panel ---- */
function AccountAndSitePanel({
  data,
  adminPath,
  toast,
}: {
  data: SettingsData;
  adminPath: string;
  toast: ReturnType<typeof useToast>;
}) {
  const [username, setUsername] = useState(data.admin.username);
  const [currentPassword, setCurrentPassword] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirmPassword, setConfirmPassword] = useState("");
  const [savingAccount, setSavingAccount] = useState(false);

  const [entryPath, setEntryPath] = useState(data.admin.path);
  const [storeURL, setStoreURL] = useState(data.admin.store_url);
  const [savingSite, setSavingSite] = useState(false);

  const handleAccountSave = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!currentPassword) {
      toast.push("warn", "修改账号或密码前需输入当前密码以验证身份");
      return;
    }
    setSavingAccount(true);
    try {
      const res = await postForm(`${adminPath}/settings/account`, {
        csrf: data.base.csrf,
        admin_username: username.trim(),
        current_password: currentPassword,
        new_password: newPassword,
        confirm_password: confirmPassword,
      });
      if (res.data.ok) {
        toast.push("success", "管理员凭据已更新，即将跳转重新登录");
        setTimeout(() => {
          window.location.href = res.data.redirect || `${adminPath}/login`;
        }, 600);
      } else {
        toast.push("error", res.data.message || "更新管理员凭据失败");
      }
    } catch {
      toast.push("error", "网络异常，请重试");
    } finally {
      setSavingAccount(false);
    }
  };

  const handleSiteSave = async (e: React.FormEvent) => {
    e.preventDefault();
    setSavingSite(true);
    try {
      const res = await postForm(`${adminPath}/settings/site`, {
        csrf: data.base.csrf,
        admin_path: entryPath.trim(),
        store_url: storeURL.trim(),
      });
      if (res.data.ok) {
        toast.push("success", "入口路径已更新，请使用新入口重新登录");
        setTimeout(() => {
          window.location.href = res.data.redirect || `${entryPath.trim()}/login`;
        }, 600);
      } else {
        toast.push("error", res.data.message || "保存入口配置失败");
      }
    } catch {
      toast.push("error", "网络异常，请重试");
    } finally {
      setSavingSite(false);
    }
  };

  return (
    <div className="space-y-5">
      <Card className="p-6">
        <form onSubmit={handleAccountSave} className="space-y-5">
          <div className="border-b border-slate-100 pb-4 dark:border-white/6">
            <h2 className="text-base font-bold text-slate-900 dark:text-white">管理员账号与密码</h2>
            <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
              修改成功后将立即吊销所有旧会话，需使用新凭据重新登录
            </p>
          </div>

          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <div>
              <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
                管理员用户名
              </label>
              <Input
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                autoComplete="username"
              />
            </div>
            <div>
              <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
                当前密码（必填）
              </label>
              <Input
                type="password"
                autoComplete="current-password"
                value={currentPassword}
                onChange={(e) => setCurrentPassword(e.target.value)}
                placeholder="输入当前登录密码以验证身份"
              />
            </div>
            <div>
              <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
                新密码（选填，至少 12 位）
              </label>
              <Input
                type="password"
                autoComplete="new-password"
                value={newPassword}
                onChange={(e) => setNewPassword(e.target.value)}
                placeholder="不修改密码请留空"
              />
            </div>
            <div>
              <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
                确认新密码
              </label>
              <Input
                type="password"
                autoComplete="new-password"
                value={confirmPassword}
                onChange={(e) => setConfirmPassword(e.target.value)}
                placeholder="再次输入新密码"
              />
            </div>
          </div>

          <div className="flex justify-end border-t border-slate-100 pt-4 dark:border-white/6">
            <Button type="submit" variant="primary" loading={savingAccount}>
              更新凭据并重新登录
            </Button>
          </div>
        </form>
      </Card>

      <Card className="p-6">
        <form onSubmit={handleSiteSave} className="space-y-5">
          <div className="border-b border-slate-100 pb-4 dark:border-white/6">
            <h2 className="text-base font-bold text-slate-900 dark:text-white">
              后台访问入口与首页跳转
            </h2>
            <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
              自定义隐藏的管理后台路径以及访问根域名 / 时的公开跳转地址
            </p>
          </div>

          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <div>
              <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
                后台入口路径
              </label>
              <Input
                value={entryPath}
                onChange={(e) => setEntryPath(e.target.value)}
                placeholder="/admin"
                className="font-mono-num"
              />
              <p className="mt-1 text-[11px] text-slate-400">必须以 / 开头，例如 /console-8f3a</p>
            </div>
            <div>
              <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
                商城首页跳转地址（选填）
              </label>
              <Input
                type="url"
                value={storeURL}
                onChange={(e) => setStoreURL(e.target.value)}
                placeholder="https://shop.example.com"
              />
            </div>
          </div>

          <div className="flex justify-end border-t border-slate-100 pt-4 dark:border-white/6">
            <Button type="submit" variant="outline" loading={savingSite}>
              保存入口配置并重新登录
            </Button>
          </div>
        </form>
      </Card>
    </div>
  );
}
