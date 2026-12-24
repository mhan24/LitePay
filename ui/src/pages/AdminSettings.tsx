import React, { useEffect, useState } from "react";
import { ArrowDown, ArrowUp, Bell, CreditCard, KeyRound, Save, ShieldCheck, SlidersHorizontal, Trash2, UserCog } from "lucide-react";
import { fetchPage, runFormAction } from "../lib/api";
import type { ProviderSettingCard, SettingsData } from "../lib/types";
import { Badge, Button, Card, cn, ConfirmDialog, Field, Input, Label, PageHeader, Separator, Switch, Textarea, toast } from "../components/ui";

const SECTIONS = ["binance", "okx", "bybit", "bitget", "checkout", "orders", "merchant", "account"] as const;
type SettingsSection = (typeof SECTIONS)[number];

const initialSection = (): SettingsSection => {
  const view = new URLSearchParams(window.location.search).get("view") as SettingsSection | null;
  return view && SECTIONS.includes(view) ? view : "binance";
};

function PanelHeader({ title, desc, right }: { title: string; desc: string; right?: React.ReactNode }) {
  return (
    <div className="flex flex-wrap items-start justify-between gap-3 border-b border-border pb-4">
      <div><h2 className="text-lg font-bold text-foreground">{title}</h2><p className="mt-1 text-xs text-muted-foreground">{desc}</p></div>
      {right}
    </div>
  );
}

export function AdminSettings({ data: initial, adminPath, onNavigate }: {
  data: SettingsData; adminPath: string; onNavigate: (url: string) => void;
}) {
  const [data, setData] = useState(initial);
  const [section, setSection] = useState<SettingsSection>(initialSection);
  const [panel, setPanel] = useState(0);
  const [saved, setSaved] = useState<{ panel: number }>();
  const onSaved = () => setSaved({ panel });
  const switchSection = (next: SettingsSection) => {
    if (next === section) return;
    setPanel(n => n + 1);
    setSection(next);
    window.history.replaceState(null, "", `${adminPath}/settings?view=${next}`);
  };

  // Refresh the saved values even after switching panels, but only reset the
  // form that initiated the save. A different panel may already have a draft.
  useEffect(() => {
    if (!saved) return;
    const controller = new AbortController();
    fetchPage(`${adminPath}/settings`, controller.signal).then(res => {
      if (controller.signal.aborted) return;
      if (res.status === 401) { window.location.replace(res.redirect || `${adminPath}/login`); return; }
      if (res.status !== 200 || res.payload?.page !== "admin_settings") throw new Error("Invalid settings response");
      setData(res.payload.data);
      setPanel(current => current === saved.panel ? current + 1 : current);
    }).catch(() => {
      if (!controller.signal.aborted) toast.warning("配置已保存，暂时无法刷新，请稍后核对");
    }).finally(() => {
      if (!controller.signal.aborted) setSaved(current => current === saved ? undefined : current);
    });
    return () => controller.abort();
  }, [adminPath, saved]);

  const activeCard = data.provider_cards.find((p) => p.key === section);
  const navCls = (active: boolean) => cn("flex w-full items-center gap-2.5 rounded-lg px-2.5 py-2 text-left text-sm font-medium transition cursor-pointer", active ? "bg-accent text-primary font-semibold" : "text-muted-foreground hover:bg-muted hover:text-foreground");

  return (
    <div className="space-y-6">
      <PageHeader title="支付配置" desc="分组管理交易所只读密钥、收银台展示、尾差规则、回调策略与管理员入口" right={
        <div className="flex items-center gap-2 text-xs text-muted-foreground">
          <Badge variant={data.collection_on ? "success" : "warning"} dot>{data.collection_on ? "收款已开启" : "尚未启用通道"}</Badge>
          {data.has_saved && <span className="font-mono-num">上次保存：{data.updated_at}</span>}
        </div>
      } />

      <div className="grid grid-cols-1 gap-6 lg:grid-cols-12">
        <aside className="lg:col-span-3">
          <Card className="space-y-3 p-2.5">
            <div>
              <div className="px-2.5 pt-1 pb-1.5 text-[10px] font-semibold tracking-wider text-muted-foreground uppercase">交易所通道</div>
              <div className="space-y-0.5">
                {data.provider_cards.map((p) => (
                  <button key={p.key} type="button" onClick={() => switchSection(p.key as SettingsSection)} className={cn(navCls(section === p.key), "justify-between")}>
                    <span className="flex min-w-0 items-center gap-2.5"><img src={p.logo} alt={p.name} className={cn("h-4 w-4 shrink-0 object-contain", p.key === "okx" && "brand-invert-dark")} /><span className="truncate">{p.display_name}</span></span>
                    <span className={cn("h-2 w-2 shrink-0 rounded-full", p.enabled ? "bg-[#00b894]" : "bg-border")} />
                  </button>
                ))}
              </div>
            </div>
            <Separator />
            <div>
              <div className="px-2.5 pb-1.5 text-[10px] font-semibold tracking-wider text-muted-foreground uppercase">网关与安全</div>
              <div className="space-y-0.5">
                {([["checkout", "收银台展示", CreditCard], ["orders", "订单与尾差规则", SlidersHorizontal], ["merchant", "商户回调策略", Bell], ["account", "管理员与入口", UserCog]] as const).map(([key, label, Icon]) => (
                  <button key={key} type="button" onClick={() => switchSection(key)} className={navCls(section === key)}><Icon className="h-4 w-4 shrink-0" /><span>{label}</span></button>
                ))}
              </div>
            </div>
          </Card>
        </aside>

        <fieldset key={panel} disabled={saved?.panel === panel} className="min-w-0 lg:col-span-9">
          {activeCard && <ProviderPanel card={activeCard} knownCurrencies={data.known_currencies} csrf={data.base.csrf} adminPath={adminPath} onSaved={onSaved} />}
          {section === "checkout" && <CheckoutPanel data={data} adminPath={adminPath} onSaved={onSaved} />}
          {section === "orders" && <OrdersRulePanel data={data} adminPath={adminPath} onSaved={onSaved} />}
          {section === "merchant" && <MerchantPanel data={data} adminPath={adminPath} onNavigate={onNavigate} onSaved={onSaved} />}
          {section === "account" && <AccountSitePanel data={data} adminPath={adminPath} />}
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

function ProviderPanel({ card, knownCurrencies, csrf, adminPath, onSaved }: { card: ProviderSettingCard; knownCurrencies: string[]; csrf: string; adminPath: string; onSaved: () => void }) {
  const [f, setF] = useState({ uid: card.uid || "", apiKey: "", apiSecret: "", passphrase: "", poll: String(card.poll_interval || 5), lookback: String(card.lookback_buffer || 5), registerURL: card.register_url || "", cur: "" });
  const [currencies, setCurrencies] = useState<string[]>(card.currencies || []);
  const [saving, setSaving] = useState<"save" | "verify" | "clear" | null>(null);
  const [confirmClear, setConfirmClear] = useState(false);

  const set = (k: keyof typeof f) => (e: React.ChangeEvent<HTMLInputElement>) => setF((p) => ({ ...p, [k]: e.target.value }));
  const submit = async (mode: "save" | "verify" | "clear") => {
    if (saving) return;
    const s = card.key;
    const needsPassword = mode === "clear" || f.uid.trim() !== (card.uid || "") || !!(f.apiKey.trim() || f.apiSecret.trim() || f.passphrase.trim());
    if (needsPassword && !f.cur) { toast.warning("修改收款 UID、API 凭据或清空平台前需输入当前密码以验证身份"); return; }
    setSaving(mode);
    const fields = mode === "clear" ? { csrf, settings_scope: s, clear_section: true, current_password: f.cur } : {
      csrf, settings_scope: s, current_password: f.cur, [`${s}_uid`]: f.uid.trim(), [`${s}_currencies`]: currencies, [`${s}_api_key`]: f.apiKey.trim(), [`${s}_api_secret`]: f.apiSecret.trim(),
      ...(card.requires_passphrase ? { [`${s}_passphrase`]: f.passphrase.trim() } : {}),
      [`${s}_poll_interval`]: f.poll.trim(), [`${s}_lookback`]: f.lookback.trim(), [`${s}_register_url`]: f.registerURL.trim(), verify_accounts: mode === "verify",
    };
    await runFormAction(`${adminPath}/settings`, fields, { okMsg: "已保存配置", errMsg: "保存失败", onOk: () => { setF((p) => ({ ...p, apiKey: "", apiSecret: "", passphrase: "", cur: "" })); setConfirmClear(false); onSaved(); } });
    setSaving(null);
  };

  return (
    <SettingsCard saving={saving !== null} className="space-y-6">
      <div className="flex flex-wrap items-start justify-between gap-4 border-b border-border pb-5">
        <div className="flex items-center gap-3.5">
          <div className="flex h-11 w-11 items-center justify-center rounded-xl border border-border bg-muted/60 p-2"><img src={card.logo} alt={card.name} className={cn("h-6 w-6 object-contain", card.key === "okx" && "brand-invert-dark")} /></div>
          <div>
            <div className="flex items-center gap-2"><h2 className="text-lg font-bold text-foreground">{card.display_name}</h2><Badge variant={card.enabled ? "success" : "secondary"} dot>{card.enabled ? "已启用" : "未启用"}</Badge></div>
            <p className="mt-1 text-xs text-muted-foreground">{card.description}</p>
          </div>
        </div>
        <Button variant="ghost" size="xs" className="text-destructive hover:bg-destructive/10 hover:text-destructive" disabled={saving !== null} onClick={() => {
          if (!f.cur) { toast.warning("清空平台前需输入当前密码以验证身份"); return; }
          setConfirmClear(true);
        }}><Trash2 className="h-3.5 w-3.5" />清空本平台</Button>
      </div>
      <div className="grid grid-cols-1 gap-5 sm:grid-cols-2">
        <Field label="收款 UID" hint="展示在收银台供买家执行站内 0 手续费转账"><Input value={f.uid} onChange={set("uid")} placeholder="交易所主账号 UID" className="font-mono-num" /></Field>
        <Field label="收款币种开关" hint="仅开启实际可核销的稳定币种类">
          <div className="grid grid-cols-2 gap-2.5">
            {knownCurrencies.map((cur) => {
              const checked = currencies.includes(cur);
              return (
                <div key={cur} className={cn("flex h-9 items-center justify-between rounded-lg border px-3 transition", checked ? "border-primary/40 bg-accent/50" : "border-border bg-card")}>
                  <span className="text-xs font-semibold text-foreground">{cur}</span>
                  <Switch checked={checked} onCheckedChange={(v) => setCurrencies((p) => (v ? (p.includes(cur) ? p : [...p, cur]) : p.filter((c) => c !== cur)))} aria-label={`启用 ${cur}`} />
                </div>
              );
            })}
          </div>
        </Field>
        <Field label="只读 API Key"><Input type="password" autoComplete="new-password" value={f.apiKey} onChange={set("apiKey")} placeholder={`当前：${card.api_key_mask}（留空保持不变）`} /></Field>
        <Field label="API Secret"><Input type="password" autoComplete="new-password" value={f.apiSecret} onChange={set("apiSecret")} placeholder={card.has_secret ? "已加密保存（留空保持不变）" : "请输入 API Secret"} /></Field>
        {card.requires_passphrase && <Field label="API Passphrase（口令）" className="sm:col-span-2"><Input type="password" autoComplete="new-password" value={f.passphrase} onChange={set("passphrase")} placeholder={card.has_passphrase ? "已加密保存（留空保持不变）" : "请输入创建 API 时设置的口令"} /></Field>}
        <Field label="轮询间隔（秒）" hint="范围 2 – 60 秒，建议 5 秒"><Input type="number" min={2} max={60} value={f.poll} onChange={set("poll")} className="font-mono-num" /></Field>
        <Field label="回看窗口（分钟）" hint="防止网络抖动漏单，建议 5 分钟"><Input type="number" min={1} max={60} value={f.lookback} onChange={set("lookback")} className="font-mono-num" /></Field>
        <Field label="注册邀请链接（选填）" hint="填写后在收银台展示「没有账号？前往注册」引导链接" className="sm:col-span-2"><Input type="url" value={f.registerURL} onChange={set("registerURL")} placeholder={card.register_placeholder} /></Field>
        <Field label="当前登录密码" hint="修改收款 UID、API 凭据或清空本平台时必填" className="sm:col-span-2"><Input type="password" autoComplete="current-password" value={f.cur} onChange={set("cur")} placeholder="仅修改币种、轮询等设置时可留空" /></Field>
      </div>
      <div className="flex flex-wrap items-center justify-end gap-2.5 border-t border-border pt-5">
        <Button variant="outline" loading={saving === "save"} disabled={saving !== null} onClick={() => submit("save")}><Save className="h-3.5 w-3.5" /><span>{card.save_label}</span></Button>
        <Button loading={saving === "verify"} disabled={saving !== null} onClick={() => submit("verify")}><ShieldCheck className="h-3.5 w-3.5" /><span>{card.verify_label}</span></Button>
      </div>
      <ConfirmDialog open={confirmClear} title={`清空 ${card.display_name} 配置？`} description="将清空该平台的 UID、已加密 API 密钥、币种与注册链接，并停止对该平台的到账轮询。" confirmLabel="确认清空" danger loading={saving === "clear"} onOpenChange={setConfirmClear} onConfirm={() => submit("clear")} />
    </SettingsCard>
  );
}

function CheckoutPanel({ data, adminPath, onSaved }: { data: SettingsData; adminPath: string; onSaved: () => void }) {
  const [note, setNote] = useState(data.checkout_note || "");
  const [order, setOrder] = useState<string[]>(data.provider_order || []);
  const [saving, setSaving] = useState(false);
  const move = (i: number, d: number) => { if (i + d < 0 || i + d >= order.length) return; const c = [...order]; [c[i], c[i + d]] = [c[i + d], c[i]]; setOrder(c); };

  return (
    <SettingsCard saving={saving}>
      <form onSubmit={async (e) => { e.preventDefault(); setSaving(true); await runFormAction(`${adminPath}/settings`, { csrf: data.base.csrf, settings_scope: "checkout", checkout_note: note, provider_order: order.join(",") }, { okMsg: "收银台配置已保存", errMsg: "保存失败", onOk: onSaved }); setSaving(false); }} className="space-y-6">
        <PanelHeader title="收银台展示" desc="自定义买家收银台的付款提示文案以及交易所排列顺序" />
        <Field label="收银台转账提示语"><Textarea rows={3} value={note} onChange={(e) => setNote(e.target.value)} placeholder="例如：请务必使用站内转账，并按精确金额（含小数）支付，0 手续费秒到账。" /></Field>
        <div className="space-y-2">
          <Label>交易所展示顺序</Label>
          {order.map((key, idx) => (
            <div key={key} className="flex items-center justify-between rounded-lg border border-border bg-muted/40 px-3.5 py-2.5">
              <div className="flex items-center gap-3">
                <span className="flex h-6 w-6 items-center justify-center rounded-md bg-secondary font-mono-num text-xs font-semibold text-muted-foreground">{idx + 1}</span>
                {data.provider_logos[key] && <img src={data.provider_logos[key]} alt={key} className={cn("h-5 w-5 object-contain", key === "okx" && "brand-invert-dark")} />}
                <span className="text-sm font-semibold text-foreground">{data.provider_names[key] || key}</span>
              </div>
              <div className="flex items-center gap-1">
                <Button variant="outline" size="icon-sm" disabled={idx === 0} onClick={() => move(idx, -1)} aria-label="上移"><ArrowUp className="h-3.5 w-3.5" /></Button>
                <Button variant="outline" size="icon-sm" disabled={idx === order.length - 1} onClick={() => move(idx, 1)} aria-label="下移"><ArrowDown className="h-3.5 w-3.5" /></Button>
              </div>
            </div>
          ))}
        </div>
        <div className="flex justify-end border-t border-border pt-4"><Button type="submit" loading={saving}><Save className="h-3.5 w-3.5" /><span>保存收银台设置</span></Button></div>
      </form>
    </SettingsCard>
  );
}

function OrdersRulePanel({ data, adminPath, onSaved }: { data: SettingsData; adminPath: string; onSaved: () => void }) {
  const [form, setForm] = useState({ order_expire_minutes: String(data.order.expire_minutes), order_amount_step: data.order.amount_step, order_max_offset: String(data.order.max_offset), order_min_amount: data.order.min_amount, order_slot_grace: String(data.order.slot_grace_seconds), order_amount_precision: String(data.order.amount_precision) });
  const [saving, setSaving] = useState(false);
  const specs: Array<{ key: keyof typeof form; label: string; type?: string; min?: number; max?: number; hint?: string }> = [
    { key: "order_expire_minutes", label: "订单有效期（分钟）", type: "number", min: 1, max: 1440 },
    { key: "order_amount_step", label: "金额尾差步长", hint: "推荐 0.01，同金额并发时自动递增" },
    { key: "order_max_offset", label: "最大尾差档位", type: "number", min: 1, max: 900 },
    { key: "order_min_amount", label: "最低应付金额" },
    { key: "order_slot_grace", label: "过期宽限期（秒）", type: "number", min: 0, max: 3600, hint: "延迟关闭尚未选择付款方式的订单。已分配金额至少保留至到期后 48 小时。" },
    { key: "order_amount_precision", label: "应付金额小数位", type: "number", min: 2, max: 6 },
  ];

  return (
    <SettingsCard saving={saving}>
      <form onSubmit={async (e) => { e.preventDefault(); setSaving(true); await runFormAction(`${adminPath}/settings`, { csrf: data.base.csrf, settings_scope: "orders", ...form }, { okMsg: "订单规则已保存", errMsg: "保存失败", onOk: onSaved }); setSaving(false); }} className="space-y-6">
        <PanelHeader title="订单与尾差规则" desc="通过唯一尾差金额区分并发订单，调整仅对新创建的订单生效" />
        <div className="grid grid-cols-1 gap-5 sm:grid-cols-2">
          {specs.map(({ key, label, hint, ...rest }) => <Field key={key} label={label} hint={hint}><Input {...rest} value={form[key]} onChange={(e) => setForm((f) => ({ ...f, [key]: e.target.value }))} className="font-mono-num" /></Field>)}
        </div>
        <div className="flex justify-end border-t border-border pt-4"><Button type="submit" loading={saving}><Save className="h-3.5 w-3.5" /><span>保存订单规则</span></Button></div>
      </form>
    </SettingsCard>
  );
}

function MerchantPanel({ data, adminPath, onNavigate, onSaved }: { data: SettingsData; adminPath: string; onNavigate: (url: string) => void; onSaved: () => void }) {
  const [reselect, setReselect] = useState(data.bepusdt_reselect);
  const [delays, setDelays] = useState(data.notify.retry_delays);
  const [maxAttempts, setMaxAttempts] = useState(String(data.notify.max_attempts));
  const [timeoutSec, setTimeoutSec] = useState(String(data.notify.timeout_seconds));
  const [saving, setSaving] = useState(false);

  return (
    <SettingsCard saving={saving}>
      <form onSubmit={async (e) => { e.preventDefault(); setSaving(true); await runFormAction(`${adminPath}/settings`, { csrf: data.base.csrf, settings_scope: "merchant", bepusdt_reselect: reselect, notify_retry_delays: delays, notify_max_attempts: maxAttempts, notify_timeout: timeoutSec }, { okMsg: "回调策略已保存", errMsg: "保存失败", onOk: onSaved }); setSaving(false); }} className="space-y-6">
        <PanelHeader title="商户回调与接入" desc="配置 BEpusdt 下单重选权限以及回调通知的重试退避策略" right={<Button variant="outline" size="xs" onClick={() => onNavigate(`${adminPath}/integration`)}><KeyRound className="h-3.5 w-3.5" /><span>管理 API Token</span></Button>} />
        <div className="flex items-center justify-between gap-4 rounded-xl border border-border bg-muted/40 p-4">
          <div><div className="text-sm font-semibold text-foreground">允许买家在收银台切换交易所与币种</div><p className="mt-0.5 text-xs text-muted-foreground">开启后，即使商户下单时指定了默认币种，买家仍可在收银台自由切换到其他已启用通道。</p></div>
          <Switch checked={reselect} onCheckedChange={setReselect} aria-label="允许买家切换方式" />
        </div>
        <div className="grid grid-cols-1 gap-5 sm:grid-cols-3">
          <Field label="重试间隔序列（秒，逗号分隔）" className="sm:col-span-3"><Input value={delays} onChange={(e) => setDelays(e.target.value)} placeholder="例如：5,15,60,300,900" className="font-mono-num" /></Field>
          <Field label="最多尝试次数"><Input type="number" min={1} max={10} value={maxAttempts} onChange={(e) => setMaxAttempts(e.target.value)} className="font-mono-num" /></Field>
          <Field label="单次超时（秒）"><Input type="number" min={3} max={60} value={timeoutSec} onChange={(e) => setTimeoutSec(e.target.value)} className="font-mono-num" /></Field>
          <Field label="当前 API Token"><div className="flex h-9 items-center rounded-lg border border-border bg-muted/50 px-3 font-mono-num text-xs text-muted-foreground">{data.bepusdt_key_mask}</div></Field>
        </div>
        <div className="flex justify-end border-t border-border pt-4"><Button type="submit" loading={saving}><Save className="h-3.5 w-3.5" /><span>保存回调策略</span></Button></div>
      </form>
    </SettingsCard>
  );
}

function AccountSitePanel({ data, adminPath }: { data: SettingsData; adminPath: string }) {
  const [acc, setAcc] = useState({ username: data.admin.username, cur: "", next: "", confirm: "" });
  const [site, setSite] = useState({ path: data.admin.path, store: data.admin.store_url, cur: "" });
  const [saving, setSaving] = useState<"acc" | "site" | null>(null);

  return (
    <div className="space-y-5">
      <Card className="p-6">
        <form onSubmit={async (e) => {
          e.preventDefault();
          if (!acc.cur) { toast.warning("修改账号或密码前需输入当前密码以验证身份"); return; }
          setSaving("acc");
          await runFormAction(`${adminPath}/settings/account`, { csrf: data.base.csrf, admin_username: acc.username.trim(), current_password: acc.cur, new_password: acc.next, confirm_password: acc.confirm }, {
            okMsg: "管理员凭据已更新，即将跳转重新登录", errMsg: "更新管理员凭据失败", onOk: (res) => setTimeout(() => { window.location.href = res.redirect || `${adminPath}/login`; }, 600),
          });
          setSaving(null);
        }} className="space-y-5">
          <PanelHeader title="管理员账号与密码" desc="修改成功后将立即吊销所有旧会话，需使用新凭据重新登录" />
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <Field label="管理员用户名"><Input value={acc.username} onChange={(e) => setAcc((p) => ({ ...p, username: e.target.value }))} autoComplete="username" /></Field>
            <Field label="当前密码（必填）"><Input type="password" autoComplete="current-password" value={acc.cur} onChange={(e) => setAcc((p) => ({ ...p, cur: e.target.value }))} placeholder="输入当前登录密码以验证身份" /></Field>
            <Field label="新密码（选填，至少 12 位）"><Input type="password" autoComplete="new-password" value={acc.next} onChange={(e) => setAcc((p) => ({ ...p, next: e.target.value }))} placeholder="不修改密码请留空" /></Field>
            <Field label="确认新密码"><Input type="password" autoComplete="new-password" value={acc.confirm} onChange={(e) => setAcc((p) => ({ ...p, confirm: e.target.value }))} placeholder="再次输入新密码" /></Field>
          </div>
          <div className="flex justify-end border-t border-border pt-4"><Button type="submit" loading={saving === "acc"}>更新凭据并重新登录</Button></div>
        </form>
      </Card>
      <Card className="p-6">
        <form onSubmit={async (e) => {
          e.preventDefault();
          if (!site.cur) { toast.warning("修改入口配置前需输入当前密码以验证身份"); return; }
          setSaving("site");
          await runFormAction(`${adminPath}/settings/site`, { csrf: data.base.csrf, admin_path: site.path.trim(), store_url: site.store.trim(), current_password: site.cur }, {
            okMsg: "入口路径已更新，请使用新入口重新登录", errMsg: "保存入口配置失败", onOk: (res) => setTimeout(() => { window.location.href = res.redirect || `${site.path.trim()}/login`; }, 600),
          });
          setSaving(null);
        }} className="space-y-5">
          <PanelHeader title="后台访问入口与首页跳转" desc="自定义隐藏的管理后台路径以及访问根域名 / 时的公开跳转地址" />
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <Field label="后台入口路径" hint="必须以 / 开头，例如 /console-8f3a"><Input value={site.path} onChange={(e) => setSite((p) => ({ ...p, path: e.target.value }))} placeholder="/admin" className="font-mono-num" /></Field>
            <Field label="商城首页跳转地址（选填）"><Input type="url" value={site.store} onChange={(e) => setSite((p) => ({ ...p, store: e.target.value }))} placeholder="https://shop.example.com" /></Field>
            <Field label="当前密码（必填）"><Input type="password" autoComplete="current-password" value={site.cur} onChange={(e) => setSite((p) => ({ ...p, cur: e.target.value }))} placeholder="输入当前登录密码以验证身份" /></Field>
          </div>
          <div className="flex justify-end border-t border-border pt-4"><Button type="submit" variant="outline" loading={saving === "site"}>保存入口配置并重新登录</Button></div>
        </form>
      </Card>
    </div>
  );
}
