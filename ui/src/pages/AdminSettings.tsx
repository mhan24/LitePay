import React, { useEffect, useState } from "react";
import { Bell, CreditCard, Key, Save, Send, Sliders, Trash, ArrowDown, ArrowUp, ShieldCheck, UserCog } from "kubai-icons-react/line";
import { fetchPage, runFormAction } from "../lib/api";
import { useT } from "../lib/i18n";
import type { ProviderSettingCard, SettingsData } from "../lib/types";
import { Badge, Button, Card, cn, ConfirmDialog, Field, Input, Label, PageHeader, Switch, Textarea, toast } from "../components/ui";

const SECTIONS = ["binance", "okx", "bybit", "bitget", "checkout", "orders", "merchant", "account"] as const;
type SettingsSection = (typeof SECTIONS)[number];
type FormFields = Parameters<typeof runFormAction>[1];
type SaveSettings = (fields: FormFields, message: string) => Promise<boolean>;

const stringField = (fields: FormFields, key: string) => {
  const value = fields[key];
  return Array.isArray(value) ? value[0] || "" : typeof value === "boolean" ? (value ? "on" : "") : value || "";
};

const listField = (fields: FormFields, key: string) => {
  const value = fields[key];
  return Array.isArray(value) ? value : typeof value === "string" && value ? value.split(",") : [];
};

const UNCONFIGURED_SECRET = "（未配置）";
const maskSecret = (value: string) =>
  !value ? UNCONFIGURED_SECRET : value.length <= 8 ? "********" : `${value.slice(0, 4)}********${value.slice(-4)}`;

function applySavedSettings(current: SettingsData, section: SettingsSection, fields: FormFields): SettingsData {
  const clear = fields.clear_section === true;
  if (current.provider_cards.some((card) => card.key === section)) {
    const apiKey = stringField(fields, `${section}_api_key`).trim();
    const apiSecret = stringField(fields, `${section}_api_secret`).trim();
    const passphrase = stringField(fields, `${section}_passphrase`).trim();
    const providerCards = current.provider_cards.map((card) => {
      if (card.key !== section) return card;
      if (clear) {
        return {
          ...card,
          enabled: false,
          uid: "",
          currencies: [],
          poll_interval: 4,
          lookback_buffer: 2,
          register_url: "",
          api_key_mask: maskSecret(""),
          has_secret: false,
          has_passphrase: false,
        };
      }
      const uid = stringField(fields, `${section}_uid`).trim();
      const currencies = listField(fields, `${section}_currencies`);
      const apiKeyMask = apiKey ? maskSecret(apiKey) : card.api_key_mask || UNCONFIGURED_SECRET;
      const hasSecret = apiSecret ? true : card.has_secret;
      const hasPassphrase = passphrase ? true : card.has_passphrase;
      const poll = Number(stringField(fields, `${section}_poll_interval`));
      const lookback = Number(stringField(fields, `${section}_lookback`));
      return {
        ...card,
        enabled:
          uid !== "" && apiKeyMask !== UNCONFIGURED_SECRET && hasSecret && (!card.requires_passphrase || hasPassphrase) && currencies.length > 0,
        uid,
        currencies,
        poll_interval: Number.isFinite(poll) ? poll : card.poll_interval,
        lookback_buffer: Number.isFinite(lookback) ? lookback : card.lookback_buffer,
        register_url: stringField(fields, `${section}_register_url`).trim(),
        api_key_mask: apiKeyMask,
        has_secret: hasSecret,
        has_passphrase: hasPassphrase,
      };
    });
    return {
      ...current,
      provider_cards: providerCards,
      collection_on: providerCards.some((card) => card.enabled),
    };
  }
  if (section === "checkout") {
    return {
      ...current,
      checkout_note: stringField(fields, "checkout_note"),
      provider_order: listField(fields, "provider_order"),
    };
  }
  if (section === "orders") {
    const numberField = (key: string, previous: number) => {
      const value = Number(stringField(fields, key));
      return Number.isFinite(value) ? value : previous;
    };
    return {
      ...current,
      order: {
        expire_minutes: numberField("order_expire_minutes", current.order.expire_minutes),
        amount_step: stringField(fields, "order_amount_step"),
        max_offset: numberField("order_max_offset", current.order.max_offset),
        min_amount: stringField(fields, "order_min_amount"),
        slot_grace_seconds: numberField("order_slot_grace", current.order.slot_grace_seconds),
        amount_precision: numberField("order_amount_precision", current.order.amount_precision),
      },
    };
  }
  if (section === "merchant") {
    const numberField = (key: string, previous: number) => {
      const value = Number(stringField(fields, key));
      return Number.isFinite(value) ? value : previous;
    };
    return {
      ...current,
      bepusdt_reselect: fields.bepusdt_reselect === true,
      notify: {
        retry_delays: stringField(fields, "notify_retry_delays"),
        max_attempts: numberField("notify_max_attempts", current.notify.max_attempts),
        timeout_seconds: numberField("notify_timeout", current.notify.timeout_seconds),
      },
    };
  }
  return current;
}

const initialSection = (): SettingsSection => {
  const view = new URLSearchParams(window.location.search).get("view") as SettingsSection | null;
  return view && SECTIONS.includes(view) ? view : "binance";
};

function PanelHeader({ title, desc, right }: { title: string; desc: string; right?: React.ReactNode }) {
  return (
    <div className="connection-head">
      <header>
        <h2>{title}</h2>
        <p className="caption">{desc}</p>
      </header>
      {right}
    </div>
  );
}

export function AdminSettings({
  data: initial,
  adminPath,
  onNavigate,
}: {
  data: SettingsData;
  adminPath: string;
  onNavigate: (url: string) => void;
}) {
  const [data, setData] = useState(initial);
  const [{ section, panel }, setView] = useState(() => ({ section: initialSection(), panel: 0 }));
  const [posting, setPosting] = useState<SettingsSection[]>([]);
  const [accountSaving, setAccountSaving] = useState<"acc" | "site" | null>(null);
  const [saved, setSaved] = useState<SettingsSection[]>([]);
  const [saveBaselines, setSaveBaselines] = useState<Partial<Record<SettingsSection, FormFields>>>({});
  const switchSection = (next: SettingsSection) => {
    if (next === section) return;
    setView((current) => ({ section: next, panel: current.panel + 1 }));
    window.history.replaceState(null, "", `${adminPath}/settings?view=${next}`);
  };

  // Switching tabs unmounts the form. Keep its lock through the POST and
  // the following read, even if the user returns before either completes.
  const save: SaveSettings = async (fields, message) => {
    setPosting((current) => [...current, section]);
    const ok = await runFormAction(`${adminPath}/settings`, fields, { okMsg: message, errMsg: "保存失败" });
    setPosting((current) => current.filter((item) => item !== section));
    if (ok) {
      setSaveBaselines((current) => ({ ...current, [section]: fields }));
      setSaved((current) => [...current, section]);
    }
    return ok;
  };

  // A later successful save supersedes any outstanding read. Refresh every
  // saved section together without resetting a draft on an unrelated tab.
  useEffect(() => {
    if (!saved.length) return;
    const controller = new AbortController();
    fetchPage(`${adminPath}/settings`, controller.signal)
      .then((res) => {
        if (controller.signal.aborted) return;
        if (res.status === 401) {
          window.location.replace(res.redirect || `${adminPath}/login`);
          return;
        }
        if (res.status !== 200 || res.payload?.page !== "admin_settings") throw new Error("Invalid settings response");
        setData(res.payload.data);
        setView((current) => (saved.includes(current.section) ? { ...current, panel: current.panel + 1 } : current));
      })
      .catch(() => {
        if (controller.signal.aborted) return;
        // The POST is already committed. Use the submitted values as the new
        // baseline so tabs and later saves cannot silently restore stale data.
        setData((current) =>
          saved.reduce((next, section) => (saveBaselines[section] ? applySavedSettings(next, section, saveBaselines[section]) : next), current)
        );
        setView((current) => (saved.includes(current.section) ? { ...current, panel: current.panel + 1 } : current));
        toast.warning("配置已保存，暂时无法刷新，请稍后核对");
      })
      .finally(() => {
        if (!controller.signal.aborted) setSaved((current) => (current === saved ? [] : current));
      });
    return () => controller.abort();
  }, [adminPath, saveBaselines, saved]);

  const activeCard = data.provider_cards.find((p) => p.key === section);
  const t = useT();

  return (
    <div className="workspace">
      <PageHeader
        title={t("settingsTitle")}
        desc={t("settingsDesc")}
        right={
          <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
            <Badge variant={data.collection_on ? "success" : "warning"} dot>
              {data.collection_on ? "收款已开启" : "尚未启用通道"}
            </Badge>
            {data.has_saved && <span className="font-mono-num">上次保存：{data.updated_at}</span>}
          </div>
        }
      />

      <div className="settings-layout">
        <aside className="preferences">
          <div>
            <h2>{t("settingsGroupChannels")}</h2>
            <div>
              {data.provider_cards.map((p) => (
                <button type="button" key={p.key} aria-pressed={section === p.key} onClick={() => switchSection(p.key as SettingsSection)}>
                  <img src={p.logo} alt="" width="20" height="20" />
                  {p.display_name}
                  <i data-on={p.enabled} />
                </button>
              ))}
            </div>
          </div>
          <div>
            <h2>{t("settingsGroupSystem")}</h2>
            <div>
              {(
                [
                  ["checkout", t("settingsTabCheckout"), "收银台", CreditCard],
                  ["orders", t("settingsTabOrders"), "订单规则", Sliders],
                  ["merchant", t("settingsTabMerchant"), "回调告警", Bell],
                  ["account", t("settingsTabAccount"), "账号安全", UserCog],
                ] as const
              ).map(([key, label, short, Icon]) => (
                <button key={key} type="button" aria-label={label} aria-pressed={section === key} onClick={() => switchSection(key)}>
                  <Icon size={20} trigger="auto" />
                  <span>{label}</span>
                  <span>{short}</span>
                </button>
              ))}
            </div>
          </div>
        </aside>
        <fieldset
          key={panel}
          disabled={accountSaving !== null || posting.includes(section) || saved.includes(section)}
          className="settings-content"
        >
          {activeCard && <ProviderPanel card={activeCard} knownCurrencies={data.known_currencies} csrf={data.base.csrf} save={save} />}
          {section === "checkout" && <CheckoutPanel data={data} save={save} />}
          {section === "orders" && <OrdersRulePanel data={data} save={save} />}
          {section === "merchant" && <MerchantPanel data={data} adminPath={adminPath} onNavigate={onNavigate} save={save} />}
          {section === "account" && <AccountSitePanel data={data} adminPath={adminPath} saving={accountSaving} setSaving={setAccountSaving} />}
        </fieldset>
      </div>
    </div>
  );
}

function SettingsCard({ saving, children, className }: { saving: boolean; children: React.ReactNode; className?: string }) {
  return (
    <fieldset disabled={saving} className="min-w-0">
      <Card className={cn("p-6", className)}>{children}</Card>
    </fieldset>
  );
}

function ProviderPanel({
  card,
  knownCurrencies,
  csrf,
  save,
}: {
  card: ProviderSettingCard;
  knownCurrencies: string[];
  csrf: string;
  save: SaveSettings;
}) {
  const [f, setF] = useState({
    uid: card.uid || "",
    apiKey: "",
    apiSecret: "",
    passphrase: "",
    poll: String(card.poll_interval || 5),
    lookback: String(card.lookback_buffer || 5),
    registerURL: card.register_url || "",
    cur: "",
  });
  const [currencies, setCurrencies] = useState<string[]>(card.currencies || []);
  const [saving, setSaving] = useState<"save" | "verify" | "clear" | null>(null);
  const [confirmClear, setConfirmClear] = useState(false);

  const set = (k: keyof typeof f) => (e: React.ChangeEvent<HTMLInputElement>) => setF((p) => ({ ...p, [k]: e.target.value }));
  const submit = async (mode: "save" | "verify" | "clear") => {
    if (saving) return;
    const s = card.key;
    const needsPassword = mode === "clear" || f.uid.trim() !== (card.uid || "") || !!(f.apiKey.trim() || f.apiSecret.trim() || f.passphrase.trim());
    if (mode !== "clear" && (!f.poll.trim() || !f.lookback.trim())) {
      toast.warning("请填写轮询间隔和回看窗口");
      return;
    }
    if (needsPassword && !f.cur) {
      toast.warning("修改收款 UID、API 凭据或清空交易所配置前需输入当前密码");
      return;
    }
    setSaving(mode);
    const fields =
      mode === "clear"
        ? { csrf, settings_scope: s, clear_section: true, current_password: f.cur }
        : {
            csrf,
            settings_scope: s,
            current_password: f.cur,
            [`${s}_uid`]: f.uid.trim(),
            [`${s}_currencies`]: currencies,
            [`${s}_currencies_present`]: true,
            [`${s}_api_key`]: f.apiKey.trim(),
            [`${s}_api_secret`]: f.apiSecret.trim(),
            ...(card.requires_passphrase ? { [`${s}_passphrase`]: f.passphrase.trim() } : {}),
            [`${s}_poll_interval`]: f.poll.trim(),
            [`${s}_lookback`]: f.lookback.trim(),
            [`${s}_register_url`]: f.registerURL.trim(),
            verify_accounts: mode === "verify",
          };
    if (await save(fields, "已保存配置")) {
      setF((p) => ({ ...p, apiKey: "", apiSecret: "", passphrase: "", cur: "" }));
      setConfirmClear(false);
    }
    setSaving(null);
  };

  return (
    <SettingsCard saving={saving !== null} className="space-y-6">
      <div className="connection-head">
        <div>
          <img src={card.logo} alt="" width="36" height="36" />
          <div>
            <div className="flex items-center gap-2">
              <h2 className="text-lg font-bold text-foreground">{card.display_name}</h2>
              <Badge variant={card.enabled ? "success" : "secondary"} dot>
                {card.enabled ? "已启用" : "未启用"}
              </Badge>
            </div>
            <p className="mt-1 text-xs text-muted-foreground">{card.description}</p>
          </div>
        </div>
        <Button
          variant="ghost"
          size="xs"
          className="text-destructive hover:bg-destructive/10 hover:text-destructive"
          disabled={saving !== null}
          onClick={() => {
            if (!f.cur) {
              toast.warning("清空平台前需输入当前密码以验证身份");
              return;
            }
            setConfirmClear(true);
          }}
        >
          <Trash className="h-3.5 w-3.5" />
          清空本平台
        </Button>
      </div>
      <div className="grid grid-cols-1 gap-5 sm:grid-cols-2">
        <Field label="收款 UID" hint="展示在收银台，供买家发起交易所站内转账">
          <Input value={f.uid} onChange={set("uid")} placeholder="交易所主账号 UID" className="font-mono-num" />
        </Field>
        <Field label="收款币种开关" hint="只开启能够核对到账的币种">
          <div className="grid grid-cols-2 gap-2.5">
            {knownCurrencies.map((cur) => {
              const checked = currencies.includes(cur);
              return (
                <div key={cur} className="coin-toggle">
                  <span className="text-xs font-semibold text-foreground">{cur}</span>
                  <Switch
                    checked={checked}
                    onCheckedChange={(v) => setCurrencies((p) => (v ? (p.includes(cur) ? p : [...p, cur]) : p.filter((c) => c !== cur)))}
                    aria-label={`启用 ${cur}`}
                  />
                </div>
              );
            })}
          </div>
        </Field>
        <Field label="只读 API Key">
          <Input
            type="password"
            autoComplete="new-password"
            value={f.apiKey}
            onChange={set("apiKey")}
            placeholder={`当前：${card.api_key_mask}（留空保持不变）`}
          />
        </Field>
        <Field label="API Secret">
          <Input
            type="password"
            autoComplete="new-password"
            value={f.apiSecret}
            onChange={set("apiSecret")}
            placeholder={card.has_secret ? "已加密保存（留空保持不变）" : "请输入 API Secret"}
          />
        </Field>
        {card.requires_passphrase && (
          <Field label="API Passphrase（口令）" className="sm:col-span-2">
            <Input
              type="password"
              autoComplete="new-password"
              value={f.passphrase}
              onChange={set("passphrase")}
              placeholder={card.has_passphrase ? "已加密保存（留空保持不变）" : "请输入创建 API 时设置的口令"}
            />
          </Field>
        )}
        <Field label="轮询间隔（秒）" hint="范围 2 – 60 秒，建议 5 秒">
          <Input required type="number" min={2} max={60} value={f.poll} onChange={set("poll")} className="font-mono-num" />
        </Field>
        <Field label="回看窗口（分钟）" hint="防止网络抖动漏单，建议 5 分钟">
          <Input required type="number" min={1} max={60} value={f.lookback} onChange={set("lookback")} className="font-mono-num" />
        </Field>
        <Field label="注册邀请链接（选填）" hint="填写后，买家可以从收银台前往交易所注册" className="sm:col-span-2">
          <Input type="url" value={f.registerURL} onChange={set("registerURL")} placeholder={card.register_placeholder} />
        </Field>
        <Field label="当前登录密码" hint="修改收款 UID、API 凭据或清空本平台配置时必填" className="sm:col-span-2">
          <Input type="password" autoComplete="current-password" value={f.cur} onChange={set("cur")} placeholder="仅修改币种、轮询等设置时可留空" />
        </Field>
      </div>
      <div className="flex flex-wrap items-center justify-end gap-2.5 border-t border-border pt-5">
        <Button variant="outline" loading={saving === "save"} disabled={saving !== null} onClick={() => submit("save")}>
          <Save className="h-3.5 w-3.5" />
          <span>{card.save_label}</span>
        </Button>
        <Button loading={saving === "verify"} disabled={saving !== null} onClick={() => submit("verify")}>
          <ShieldCheck className="h-3.5 w-3.5" />
          <span>{card.verify_label}</span>
        </Button>
      </div>
      <ConfirmDialog
        open={confirmClear}
        title={`清空 ${card.display_name} 配置？`}
        description="将清空该交易所的 UID、已加密 API 密钥、币种与注册链接，并停止该交易所的到账轮询。"
        confirmLabel="确认清空"
        danger
        loading={saving === "clear"}
        onOpenChange={setConfirmClear}
        onConfirm={() => submit("clear")}
      />
    </SettingsCard>
  );
}

function CheckoutPanel({ data, save }: { data: SettingsData; save: SaveSettings }) {
  const [note, setNote] = useState(data.checkout_note || "");
  const [order, setOrder] = useState<string[]>(data.provider_order || []);
  const [saving, setSaving] = useState(false);
  const move = (i: number, d: number) => {
    if (i + d < 0 || i + d >= order.length) return;
    const c = [...order];
    [c[i], c[i + d]] = [c[i + d], c[i]];
    setOrder(c);
  };

  return (
    <SettingsCard saving={saving}>
      <form
        onSubmit={async (e) => {
          e.preventDefault();
          setSaving(true);
          await save(
            { csrf: data.base.csrf, settings_scope: "checkout", checkout_note: note, provider_order: order.join(",") },
            "收银台配置已保存"
          );
          setSaving(false);
        }}
        className="space-y-6"
      >
        <PanelHeader title="收银台展示" desc="设置买家看到的转账提示和交易所顺序" />
        <Field label="收银台转账提示语">
          <Textarea
            rows={3}
            value={note}
            onChange={(e) => setNote(e.target.value)}
            placeholder="请使用站内转账，按收银台显示的金额付款，保留所有小数位。"
          />
        </Field>
        <div className="space-y-2">
          <Label>交易所展示顺序</Label>
          {order.map((key, idx) => (
            <div key={key} className="priority-row">
              <div className="flex items-center gap-3">
                <span className="tabular text-primary">{idx + 1}</span>
                {data.provider_logos[key] && <img src={data.provider_logos[key]} alt={key} className="h-5 w-5 rounded bg-white object-contain" />}
                <span className="text-sm font-semibold text-foreground">{data.provider_names[key] || key}</span>
              </div>
              <div className="flex items-center gap-1">
                <Button variant="outline" size="icon-sm" disabled={idx === 0} onClick={() => move(idx, -1)} aria-label="上移">
                  <ArrowUp className="h-3.5 w-3.5" />
                </Button>
                <Button variant="outline" size="icon-sm" disabled={idx === order.length - 1} onClick={() => move(idx, 1)} aria-label="下移">
                  <ArrowDown className="h-3.5 w-3.5" />
                </Button>
              </div>
            </div>
          ))}
        </div>
        <div className="flex justify-end border-t border-border pt-4">
          <Button type="submit" loading={saving}>
            <Save className="h-3.5 w-3.5" />
            <span>保存收银台设置</span>
          </Button>
        </div>
      </form>
    </SettingsCard>
  );
}

function OrdersRulePanel({ data, save }: { data: SettingsData; save: SaveSettings }) {
  const [form, setForm] = useState({
    order_expire_minutes: String(data.order.expire_minutes),
    order_amount_step: data.order.amount_step,
    order_max_offset: String(data.order.max_offset),
    order_min_amount: data.order.min_amount,
    order_slot_grace: String(data.order.slot_grace_seconds),
    order_amount_precision: String(data.order.amount_precision),
  });
  const [saving, setSaving] = useState(false);
  const specs: Array<{ key: keyof typeof form; label: string; type?: string; min?: number; max?: number; hint?: string }> = [
    { key: "order_expire_minutes", label: "订单有效期（分钟）", type: "number", min: 1, max: 1440 },
    { key: "order_amount_step", label: "金额尾差步长", hint: "推荐 0.01，同金额并发时自动递增" },
    { key: "order_max_offset", label: "最大尾差档位", type: "number", min: 1, max: 900 },
    { key: "order_min_amount", label: "最低应付金额" },
    {
      key: "order_slot_grace",
      label: "过期宽限期（秒）",
      type: "number",
      min: 0,
      max: 3600,
      hint: "延迟关闭尚未选择付款方式的订单。已分配金额至少保留至到期后 48 小时。",
    },
    { key: "order_amount_precision", label: "应付金额小数位", type: "number", min: 2, max: 6 },
  ];

  return (
    <SettingsCard saving={saving}>
      <form
        onSubmit={async (e) => {
          e.preventDefault();
          setSaving(true);
          await save({ csrf: data.base.csrf, settings_scope: "orders", ...form }, "订单规则已保存");
          setSaving(false);
        }}
        className="space-y-6"
      >
        <PanelHeader title="订单与尾差规则" desc="用小数尾差区分同价订单。修改后只对新订单生效。" />
        <div className="grid grid-cols-1 gap-5 sm:grid-cols-2">
          {specs.map(({ key, label, hint, ...rest }) => (
            <Field key={key} label={label} hint={hint}>
              <Input
                required
                {...rest}
                value={form[key]}
                onChange={(e) => setForm((f) => ({ ...f, [key]: e.target.value }))}
                className="font-mono-num"
              />
            </Field>
          ))}
        </div>
        <div className="flex justify-end border-t border-border pt-4">
          <Button type="submit" loading={saving}>
            <Save className="h-3.5 w-3.5" />
            <span>保存订单规则</span>
          </Button>
        </div>
      </form>
    </SettingsCard>
  );
}

function MerchantPanel({
  data,
  adminPath,
  onNavigate,
  save,
}: {
  data: SettingsData;
  adminPath: string;
  onNavigate: (url: string) => void;
  save: SaveSettings;
}) {
  const [reselect, setReselect] = useState(data.bepusdt_reselect);
  const [delays, setDelays] = useState(data.notify.retry_delays);
  const [maxAttempts, setMaxAttempts] = useState(String(data.notify.max_attempts));
  const [timeoutSec, setTimeoutSec] = useState(String(data.notify.timeout_seconds));
  const [tgEnabled, setTgEnabled] = useState(Boolean(data.notify.telegram_enabled));
  const [tgToken, setTgToken] = useState("");
  const [tgChatID, setTgChatID] = useState(data.notify.telegram_chat_id || "");
  const [tgAPIBase, setTgAPIBase] = useState(data.notify.telegram_api_base || "https://api.telegram.org");
  const [curPass, setCurPass] = useState("");
  const [testingTg, setTestingTg] = useState(false);
  const [saving, setSaving] = useState(false);
  const t = useT();

  return (
    <SettingsCard saving={saving}>
      <form
        onSubmit={async (e) => {
          e.preventDefault();
          if (tgToken.trim() && !curPass) {
            toast.warning("修改 Telegram Bot Token 前需输入当前密码验证身份");
            return;
          }
          setSaving(true);
          await save(
            {
              csrf: data.base.csrf,
              settings_scope: "merchant",
              current_password: curPass,
              bepusdt_reselect: reselect,
              notify_retry_delays: delays,
              notify_max_attempts: maxAttempts,
              notify_timeout: timeoutSec,
              telegram_present: "1",
              telegram_enabled: tgEnabled,
              telegram_bot_token: tgToken.trim(),
              telegram_chat_id: tgChatID.trim(),
              telegram_api_base: tgAPIBase.trim(),
            },
            "回调与告警策略已保存"
          );
          setTgToken("");
          setCurPass("");
          setSaving(false);
        }}
        className="space-y-6"
      >
        <PanelHeader
          title="商户回调与接入"
          desc="设置买家能否重选付款方式，以及回调失败后的重试间隔"
          right={
            <Button variant="outline" size="xs" onClick={() => onNavigate(`${adminPath}/integration`)}>
              <Key className="h-3.5 w-3.5" />
              <span>管理 API Token</span>
            </Button>
          }
        />
        <div className="flex items-center justify-between gap-4">
          <div>
            <div className="text-sm font-semibold text-foreground">允许买家在收银台切换交易所与币种</div>
            <p className="mt-0.5 text-xs text-muted-foreground">开启后，买家可在商户允许的范围内切换可用通道。商户禁止重选的订单仍会锁定。</p>
          </div>
          <Switch checked={reselect} onCheckedChange={setReselect} aria-label="允许买家切换方式" />
        </div>
        <div className="grid grid-cols-1 gap-5 sm:grid-cols-3">
          <Field
            label="重试间隔序列（秒，逗号分隔）"
            hint="每项 0 至 3600 秒，填 0 时使用默认间隔 5 秒。超过序列长度后沿用最后一项。"
            className="sm:col-span-3"
          >
            <Input
              required
              value={delays}
              onChange={(e) => setDelays(e.target.value)}
              placeholder="例如：5,15,60,300,900"
              className="font-mono-num"
            />
          </Field>
          <Field label="最多尝试次数">
            <Input
              required
              type="number"
              min={1}
              max={10}
              value={maxAttempts}
              onChange={(e) => setMaxAttempts(e.target.value)}
              className="font-mono-num"
            />
          </Field>
          <Field label="单次超时（秒）">
            <Input
              required
              type="number"
              min={3}
              max={60}
              value={timeoutSec}
              onChange={(e) => setTimeoutSec(e.target.value)}
              className="font-mono-num"
            />
          </Field>
          <Field label="当前 API Token">
            <div className="flex h-9 items-center rounded-lg border border-border bg-muted/50 px-3 font-mono-num text-xs text-muted-foreground">
              {data.bepusdt_key_mask}
            </div>
          </Field>
        </div>

        <div className="space-y-4 border-t border-border pt-5">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div>
              <div className="text-sm font-semibold text-foreground">{t("tgTitle")}</div>
              <p className="mt-0.5 text-xs text-muted-foreground">{t("tgDesc")}</p>
            </div>
            <div className="flex items-center gap-2.5">
              <Button
                variant="outline"
                size="xs"
                loading={testingTg}
                disabled={saving || testingTg}
                onClick={async () => {
                  setTestingTg(true);
                  await runFormAction(
                    `${adminPath}/settings/telegram/test`,
                    {
                      csrf: data.base.csrf,
                      telegram_bot_token: tgToken.trim(),
                      telegram_chat_id: tgChatID.trim(),
                      telegram_api_base: tgAPIBase.trim(),
                    },
                    { okMsg: "Telegram 测试告警已发送", errMsg: "Telegram 测试发送失败" }
                  );
                  setTestingTg(false);
                }}
              >
                <Send size={14} strokeWidth={1.85} />
                <span>{t("tgTestBtn")}</span>
              </Button>
              <Switch checked={tgEnabled} onCheckedChange={setTgEnabled} aria-label="开启 Telegram 告警" />
            </div>
          </div>
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <Field label="Bot Token">
              <Input
                type="password"
                autoComplete="new-password"
                value={tgToken}
                onChange={(e) => setTgToken(e.target.value)}
                placeholder={data.notify.telegram_has_token ? `当前：${data.notify.telegram_bot_token_mask}（留空保持不变）` : "123456789:AAH…"}
              />
            </Field>
            <Field label="Chat ID">
              <Input value={tgChatID} onChange={(e) => setTgChatID(e.target.value)} placeholder="-1001234567890" className="font-mono-num" />
            </Field>
            <Field label="Telegram API 地址（选填）">
              <Input value={tgAPIBase} onChange={(e) => setTgAPIBase(e.target.value)} placeholder="https://api.telegram.org" />
            </Field>
            <Field label="当前登录密码" hint={t("tgPasswordHint")}>
              <Input
                type="password"
                autoComplete="current-password"
                value={curPass}
                onChange={(e) => setCurPass(e.target.value)}
                placeholder="未修改 Bot Token 时可留空"
              />
            </Field>
          </div>
        </div>

        <div className="flex justify-end border-t border-border pt-4">
          <Button type="submit" loading={saving}>
            <Save className="h-3.5 w-3.5" />
            <span>{t("saveMerchantBtn")}</span>
          </Button>
        </div>
      </form>
    </SettingsCard>
  );
}

function AccountSitePanel({
  data,
  adminPath,
  saving,
  setSaving,
}: {
  data: SettingsData;
  adminPath: string;
  saving: "acc" | "site" | null;
  setSaving: (value: "acc" | "site" | null) => void;
}) {
  const [acc, setAcc] = useState({ username: data.admin.username, cur: "", next: "", confirm: "" });
  const [site, setSite] = useState({ path: data.admin.path, store: data.admin.store_url, cur: "" });

  return (
    <div className="space-y-5">
      <Card className="p-6">
        <form
          onSubmit={async (e) => {
            e.preventDefault();
            if (saving) return;
            if (!acc.cur) {
              toast.warning("修改账号或密码前需输入当前密码验证身份");
              return;
            }
            setSaving("acc");
            const ok = await runFormAction(
              `${adminPath}/settings/account`,
              {
                csrf: data.base.csrf,
                admin_username: acc.username.trim(),
                current_password: acc.cur,
                new_password: acc.next,
                confirm_password: acc.confirm,
              },
              {
                okMsg: "管理员凭据已更新，即将跳转重新登录",
                errMsg: "更新管理员凭据失败",
                onOk: (res) =>
                  setTimeout(() => {
                    window.location.href = res.redirect || `${adminPath}/login`;
                  }, 600),
              }
            );
            if (!ok) setSaving(null);
          }}
          className="space-y-5"
        >
          <PanelHeader title="管理员账号与密码" desc="保存后，所有已登录的设备都会退出。请使用新账号或密码重新登录。" />
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <Field label="管理员用户名">
              <Input value={acc.username} onChange={(e) => setAcc((p) => ({ ...p, username: e.target.value }))} autoComplete="username" />
            </Field>
            <Field label="当前密码（必填）">
              <Input
                type="password"
                autoComplete="current-password"
                value={acc.cur}
                onChange={(e) => setAcc((p) => ({ ...p, cur: e.target.value }))}
                placeholder="输入当前登录密码以验证身份"
              />
            </Field>
            <Field label="新密码（选填，至少 12 位）">
              <Input
                type="password"
                autoComplete="new-password"
                value={acc.next}
                onChange={(e) => setAcc((p) => ({ ...p, next: e.target.value }))}
                placeholder="不修改密码请留空"
              />
            </Field>
            <Field label="确认新密码">
              <Input
                type="password"
                autoComplete="new-password"
                value={acc.confirm}
                onChange={(e) => setAcc((p) => ({ ...p, confirm: e.target.value }))}
                placeholder="再次输入新密码"
              />
            </Field>
          </div>
          <div className="flex justify-end border-t border-border pt-4">
            <Button type="submit" loading={saving === "acc"}>
              更新凭据并重新登录
            </Button>
          </div>
        </form>
      </Card>
      <Card className="p-6">
        <form
          onSubmit={async (e) => {
            e.preventDefault();
            if (saving) return;
            if (!site.cur) {
              toast.warning("修改入口配置前需输入当前密码验证身份");
              return;
            }
            setSaving("site");
            const ok = await runFormAction(
              `${adminPath}/settings/site`,
              { csrf: data.base.csrf, admin_path: site.path.trim(), store_url: site.store.trim(), current_password: site.cur },
              {
                okMsg: "入口路径已更新，请使用新入口重新登录",
                errMsg: "保存入口配置失败",
                onOk: (res) =>
                  setTimeout(() => {
                    window.location.href = res.redirect || `${site.path.trim()}/login`;
                  }, 600),
              }
            );
            if (!ok) setSaving(null);
          }}
          className="space-y-5"
        >
          <PanelHeader title="后台访问入口与首页跳转" desc="设置后台登录路径，以及访问网站首页 / 时跳转的地址" />
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <Field label="后台入口路径" hint="必须以 / 开头，例如 /console-8f3a">
              <Input
                value={site.path}
                onChange={(e) => setSite((p) => ({ ...p, path: e.target.value }))}
                placeholder="/admin"
                className="font-mono-num"
              />
            </Field>
            <Field label="商城首页跳转地址（选填）">
              <Input
                type="url"
                value={site.store}
                onChange={(e) => setSite((p) => ({ ...p, store: e.target.value }))}
                placeholder="https://shop.example.com"
              />
            </Field>
            <Field label="当前密码（必填）">
              <Input
                type="password"
                autoComplete="current-password"
                value={site.cur}
                onChange={(e) => setSite((p) => ({ ...p, cur: e.target.value }))}
                placeholder="输入当前登录密码以验证身份"
              />
            </Field>
          </div>
          <div className="flex justify-end border-t border-border pt-4">
            <Button type="submit" variant="outline" loading={saving === "site"}>
              保存入口配置并重新登录
            </Button>
          </div>
        </form>
      </Card>
    </div>
  );
}
