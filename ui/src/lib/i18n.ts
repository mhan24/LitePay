import { createContext, useCallback, useContext, useEffect, useState } from "react";

export type Lang = "zh-CN" | "en";

const KEY = "litepay-lang";

function readInitialLang(): Lang {
  try {
    const saved = localStorage.getItem(KEY);
    if (saved === "zh-CN" || saved === "en") return saved;
  } catch {
    /* ignore storage errors */
  }
  return "zh-CN";
}

export const LanguageContext = createContext<{ lang: Lang; toggle: () => void }>({
  lang: "zh-CN",
  toggle: () => {},
});

export function useLangState() {
  const [lang, setLang] = useState<Lang>(readInitialLang);
  useEffect(() => {
    document.documentElement.lang = lang;
    try {
      localStorage.setItem(KEY, lang);
    } catch {
      /* ignore */
    }
  }, [lang]);
  const toggle = useCallback(() => setLang((cur) => (cur === "zh-CN" ? "en" : "zh-CN")), []);
  return { lang, toggle };
}

export const useLang = () => useContext(LanguageContext);

const dict = {
  "zh-CN": {
    langSwitch: "English",
    switchToLight: "切换浅色主题",
    switchToDark: "切换深色主题",
    refresh: "刷新",
    // Nav & Shell
    navDashboard: "收款概览",
    navOrders: "订单管理",
    navSettings: "支付配置",
    navIntegration: "商城接入",
    navAudit: "操作审计",
    accountTitle: "管理员账户",
    accountSecurity: "账号密码与后台入口",
    signOut: "退出登录",
    // Login
    consoleTitle: "商户控制台",
    loginSubtitle: "登录后管理收款通道、订单与回调",
    usernameLabel: "管理员账号",
    usernamePlaceholder: "请输入用户名",
    passwordLabel: "访问密码",
    passwordPlaceholder: "请输入密码",
    loginBtn: "继续登录",
    // Dashboard
    configureChannels: "配置通道",
    statReadyChannels: "就绪收款通道",
    statPendingCallbacks: "待确认回调",
    statHistoricalQueue: "历史补查队列",
    statManualReviews: "待人工复核",
    recentOrders: "最新订单",
    allOrders: "全部订单",
    exchangeChannels: "交易所通道",
    recentPoll: "最近轮询",
    cancelRefundQueue: "已取消入账复核",
    runtimeTelemetry: "运行遥测",
    tabEvidence: "未匹配流水",
    tabCallbacks: "待确认通知",
    tabReviews: "待人工复核",
    recentRecords: "近期记录",
    dailyChartTitle: "近 14 天已核销成交趋势",
    dailyChartSub: "按 UTC 自然日汇总",
    dailyChartEmpty: "近 14 天暂无已核销订单",
    // Orders
    ordersTitle: "订单管理",
    refreshList: "刷新列表",
    searchOrdersPlaceholder: "商户订单号或网关流水号",
    searchBtn: "查询",
    noMatchingOrders: "没有符合条件的订单",
    resetFilters: "重置筛选条件",
    // Integration
    integrationTitle: "商城接入",
    integrationDesc: "兼容 BEpusdt 协议，可直接对接独角数卡、发卡系统或自研商城",
    endpointsTitle: "接口端点",
    endpointsDesc: "复制后填写到商城支付网关配置",
    // Settings
    settingsTitle: "支付配置",
    settingsDesc: "管理交易所凭据、收银台、金额尾差、回调和后台入口",
    settingsGroupChannels: "交易所通道",
    settingsGroupSystem: "网关与安全",
    settingsTabCheckout: "收银台展示",
    settingsTabOrders: "订单与尾差规则",
    settingsTabMerchant: "商户回调与告警",
    settingsTabAccount: "管理员与入口",
    tgTitle: "Telegram 运维告警通知",
    tgDesc: "在取消同步异常、通道扫描故障或回调耗尽时推送至指定 Telegram 会话。",
    tgTestBtn: "发送测试告警",
    tgPasswordHint: "修改 Bot Token 时需输入当前登录密码验证身份",
    saveMerchantBtn: "保存回调与告警策略",
    // Cashier
    orderAmount: "订单金额",
    orderDetails: "订单详情",
    merchantOrderNo: "商户订单号",
    gatewayTradeNo: "网关流水号",
    createdAt: "创建时间",
    expiresAt: "付款截止",
    exchangeRate: "折算汇率",
    remaining: "剩余",
    chooseProvider: "选择付款交易所",
    chooseCurrency: "选择付款币种",
    chooseProviderCurrency: "选择 {provider} 付款币种",
    changeMethod: "更换方式",
    unavailable: "暂不可用",
    payNow: "去付款",
    registerAt: "注册 {provider}",
    noCurrencies: "暂无可用币种，请联系商户。",
    internalTransfer: "{provider} 站内转账",
    amountDueHint: "应付金额 · 保留所有小数位",
    copyAmount: "复制应付金额",
    payeeUid: "收款 UID",
    copyUid: "复制收款 UID",
    transferNotice: "在 {provider} App 内选择「站内转账」或「内部转账」，向上述 UID 转入 {amount} {currency}。金额不符将无法自动核对。",
    waitingLive: "等待到账 · 实时监听中，确认后页面将自动刷新。请勿重复付款。",
    waitingPoll: "等待到账，确认后页面将自动刷新。请勿重复付款。",
    footerNote: "仅支持交易所站内转账",
    returnToStore: "返回商城",
    redirecting: "{seconds} 秒后自动跳转…",
    settledAmount: "到账金额",
    reviewAmount: "核对到账金额",
    copy: "复制",
    copied: "已复制",
    // Audit
    auditTitle: "操作审计",
    auditDesc: "汇总人工补单、重发回调、历史补查、退款凭证登记与冲突核对记录",
    auditEmpty: "暂无操作审计记录。",
    auditColTime: "时间",
    auditColAction: "操作类型",
    auditColOrder: "关联订单",
    auditColActor: "操作人",
    auditColDetail: "详情",
    act_retry_notify: "重发商户回调",
    act_reconcile_payment: "人工补单核销",
    act_historical_scan: "历史到账补查",
    act_refund_record: "登记退款凭证",
    act_dispute_review: "冲突流水核对",
  },
  en: {
    langSwitch: "中文",
    switchToLight: "Switch to light theme",
    switchToDark: "Switch to dark theme",
    refresh: "Refresh",
    navDashboard: "Overview",
    navOrders: "Orders",
    navSettings: "Settings",
    navIntegration: "Integration",
    navAudit: "Audit Log",
    accountTitle: "Admin account",
    accountSecurity: "Account & admin path",
    signOut: "Sign out",
    consoleTitle: "Merchant Console",
    loginSubtitle: "Sign in to manage channels, orders, and webhooks",
    usernameLabel: "Username",
    usernamePlaceholder: "Enter username",
    passwordLabel: "Password",
    passwordPlaceholder: "Enter password",
    loginBtn: "Continue",
    configureChannels: "Channels",
    statReadyChannels: "Ready channels",
    statPendingCallbacks: "Pending webhooks",
    statHistoricalQueue: "Historical queue",
    statManualReviews: "Pending reviews",
    recentOrders: "Recent orders",
    allOrders: "All orders",
    exchangeChannels: "Exchange channels",
    recentPoll: "Last poll",
    cancelRefundQueue: "Canceled deposit reviews",
    runtimeTelemetry: "Runtime telemetry",
    tabEvidence: "Unmatched deposits",
    tabCallbacks: "Pending callbacks",
    tabReviews: "Confirmation reviews",
    recentRecords: "Recent records",
    dailyChartTitle: "14-day settled volume",
    dailyChartSub: "Grouped by UTC date",
    dailyChartEmpty: "No settled orders in the last 14 days",
    ordersTitle: "Orders",
    refreshList: "Refresh",
    searchOrdersPlaceholder: "Merchant order ID or trade ID",
    searchBtn: "Search",
    noMatchingOrders: "No matching orders",
    resetFilters: "Reset filters",
    integrationTitle: "Store Integration",
    integrationDesc: "BEpusdt-compatible API for Dujiao-Next and custom storefronts",
    endpointsTitle: "API Endpoints",
    endpointsDesc: "Copy into your storefront payment gateway settings",
    settingsTitle: "Settings",
    settingsDesc: "Manage exchange credentials, checkout display, quote rules, webhooks, and admin access",
    settingsGroupChannels: "Exchange Channels",
    settingsGroupSystem: "Gateway & Security",
    settingsTabCheckout: "Checkout Display",
    settingsTabOrders: "Order & Quote Rules",
    settingsTabMerchant: "Webhooks & Alerts",
    settingsTabAccount: "Admin & Entry Path",
    tgTitle: "Telegram Operational Alerts",
    tgDesc: "Send alerts on cancel-sync errors, channel poll failures, or exhausted webhooks.",
    tgTestBtn: "Send test alert",
    tgPasswordHint: "Current password is required when updating the Bot Token",
    saveMerchantBtn: "Save webhook & alert settings",
    orderAmount: "Order amount",
    orderDetails: "Order details",
    merchantOrderNo: "Merchant order ID",
    gatewayTradeNo: "Gateway trade ID",
    createdAt: "Created at",
    expiresAt: "Expires at",
    exchangeRate: "Exchange rate",
    remaining: "Left",
    chooseProvider: "Select exchange",
    chooseCurrency: "Select currency",
    chooseProviderCurrency: "Select {provider} currency",
    changeMethod: "Change method",
    unavailable: "Unavailable",
    payNow: "Pay",
    registerAt: "Sign up on {provider}",
    noCurrencies: "No currencies available. Please contact the merchant.",
    internalTransfer: "{provider} Internal Transfer",
    amountDueHint: "Exact amount · include all decimals",
    copyAmount: "Copy amount",
    payeeUid: "Recipient UID",
    copyUid: "Copy UID",
    transferNotice: "Use Internal Transfer in the {provider} app to send exactly {amount} {currency} to the UID above. Incorrect amounts cannot match automatically.",
    waitingLive: "Awaiting payment · live updates connected. Do not pay twice.",
    waitingPoll: "Awaiting payment · page refreshes automatically. Do not pay twice.",
    footerNote: "Exchange internal transfers only",
    returnToStore: "Return to store",
    redirecting: "Redirecting in {seconds}s…",
    settledAmount: "Amount received",
    reviewAmount: "Amount under review",
    copy: "Copy",
    copied: "Copied",
    auditTitle: "Audit Log",
    auditDesc: "Manual reconciliations, webhook retries, historical scans, refund records, and dispute reviews",
    auditEmpty: "No operational audit entries yet.",
    auditColTime: "Time",
    auditColAction: "Action",
    auditColOrder: "Order",
    auditColActor: "Operator",
    auditColDetail: "Details",
    act_retry_notify: "Webhook retry",
    act_reconcile_payment: "Manual reconcile",
    act_historical_scan: "Historical rescan",
    act_refund_record: "Refund recorded",
    act_dispute_review: "Dispute reviewed",
  },
} as const;

export type MsgKey = keyof (typeof dict)["zh-CN"];

export function useT() {
  const { lang } = useLang();
  return useCallback(
    (key: MsgKey, vars?: Record<string, string | number>) => {
      const text = dict[lang][key];
      if (!vars) return text;
      return text.replace(/\{(\w+)\}/g, (_, k) => String(vars[k] ?? ""));
    },
    [lang]
  );
}
