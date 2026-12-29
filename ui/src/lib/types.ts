export interface BootstrapPayload<T = any> {
  page:
    | "cashier"
    | "result"
    | "buyer_error"
    | "admin_login"
    | "admin_dashboard"
    | "admin_orders"
    | "admin_order"
    | "admin_settings"
    | "admin_integration"
    | "admin_audit"
    | "admin_error";
  title: string;
  admin_path: string;
  data: T;
}

interface CurrencyOption {
  currency: string; icon: string; enabled: boolean; selected: boolean;
}

interface ProviderOption {
  key: string; name: string; currencies: CurrencyOption[]; logo: string;
  enabled: boolean; selected: boolean; register_url?: string;
  success_label?: string; has_success_rate: boolean;
}

export interface CashierData {
  review_amounts?: string[]; cancellation_review: boolean; refund_recorded: boolean;
  refund_recheck: boolean; notify_status?: string; settlement_pending: boolean;
  merchant_review: boolean; title?: string; provider: string; provider_name: string;
  provider_logo: string; trade_no: string; out_trade_no: string; name: string;
  amount: string; currency: string; origin_money: string; uid: string; has_payee: boolean;
  note: string; remain_seconds: number; total_seconds: number; return_url: string;
  status: string; created_at: string; expired_at: string;
  providers?: ProviderOption[]; currency_options?: CurrencyOption[];
  selection_changes?: number; can_reselect: boolean; needs_provider: boolean; needs_currency: boolean;
}

export interface BuyerErrorData {
  title: string; detail: string; can_reselect: boolean; trade_no?: string; retryable?: boolean;
}

export interface AdminBase {
  active: string; user: string; csrf: string; flash?: string;
  flash_ok: boolean; flash_warn: boolean; proxy_warning: boolean;
  proxy_notice?: string; title: string;
}

export interface OrderItem {
  id: number; trade_no: string; out_trade_no: string; name: string;
  original: string; pay_amount: string; has_pay: boolean;
  provider: string; provider_label: string; currency: string; receiver: string;
  status: string; created_at: string; created_short: string;
  selected_at?: string; expires_at: string; paid_at?: string;
}

interface TransactionItem {
  provider: string; provider_label: string; event_id: string; reference: string;
  receiver: string; currency: string; amount: string; amount_uncertain: boolean;
  state: string; state_label: string; reason: string; reason_label: string;
  raw_amount?: string; assets?: string; claimed: boolean; occurred_at: string;
}

interface CallbackItem {
  state: string; state_label: string; last_error?: string; last_error_label?: string;
  trade_no?: string; out_trade_no?: string; attempts: number;
  next_at?: string; delivered: boolean; delivered_at?: string;
}

interface ProviderChannelCard {
  key: string; name: string; display_name: string; logo: string;
  configured: boolean; ready: boolean; reason?: string; has_scan: boolean;
  last_success?: string; scanned_until?: string; last_error?: string; pending_error?: string;
}

export interface DashboardData {
  base: AdminBase; orders: OrderItem[]; evidence: TransactionItem[]; callbacks: CallbackItem[];
  exhausted_callbacks: number;
  queues: {
    cancellation_review_waiting: number; final_review_waiting: number; oldest_final_window_seconds: number;
    callback_waiting: number; callback_in_flight: number; callback_review: number;
    oldest_callback_seconds: number; historical_pending: number;
    historical_remaining_seconds: number; oldest_historical_seconds: number;
  };
  cancel_warning: boolean; cancel_required: boolean;
  cancel_health: {
    failures: number; missing: number; conflicts: number;
    discovery_pending: number; discovery_lag_seconds: number; last_success: string;
  };
  channels: ProviderChannelCard[]; active_channels: number; ready_channels: number;
  binance_usage?: { requests: number; minute_uid_weight: number };
  merchant_review_callbacks: number; review_confirmations: number;
  ton_checkpoints: Array<{ pages: number; lt: string; from: string; to: string }>;
  confirmation_reviews: Array<{ provider: string; provider_label: string; event_id: string; deadline: string; order_id?: number | null; trade_no?: string; candidate_trade_no?: string }>;
  cancellation_review_queue: Array<{ trade_no: string; provider: string; provider_label: string; event_id: string }>;
  daily?: Array<{ date: string; count: number; amount: string }>;
}

export interface AuditData {
  base: AdminBase;
  items: Array<{ time: string; action: string; trade_no: string; actor: string; detail: string }>;
}

export interface OrdersData {
  base: AdminBase; orders: OrderItem[]; page: number; prev: number; next: number;
  query: string; status: string;
  status_filters: Array<{ value: string; label: string; active: boolean }>;
}

export interface OrderDetailData {
  base: AdminBase; order: OrderItem; transactions: TransactionItem[]; callbacks: CallbackItem[];
  logs: Array<{ attempt: number; status_code: number; success: boolean; error: string; error_label: string; created_at: string }>;
  recoveries: Array<{ operator: string; reason: string; previous_attempts: number; created_at: string }>;
  confirmations: Array<{ provider: string; provider_label: string; event_id: string; state: string; state_label: string; deadline: string }>;
  payment_attempts: Array<{ provider: string; provider_label: string; receiver: string; currency: string; amount: string; selected_at: string; expires_at: string }>;
  payment_recoveries: Array<{ provider: string; provider_label: string; event_id: string; operator: string; reason: string; created_at: string }>;
  historical_scans: Array<{ automatic: boolean; provider: string; provider_label: string; state: string; state_label: string; cursor: string; operator: string; reason: string; last_error: string }>;
  cancellation_reviews: Array<{ id: number; provider: string; provider_label: string; event_id: string; state: string; refund_reference: string; operator: string; amount: string; currency: string; receiver: string; evidence_state: string; evidence_state_label: string; current: boolean }>;
  cancellation_review_audits: Array<{ provider_label: string; event_id: string; current_generation: boolean; operator: string; refund_reference: string; reason: string; created_at: string }>;
  review_generation: string;
  pending_disputes: TransactionItem[];
  shared_receipts: Array<{ provider: string; provider_label: string; event_id: string; trade_no: string; amount: string; currency: string }>;
  dispute_audits: Array<{ provider_label: string; event_id: string; outcome: "excluded" | "refunded"; reference: string; operator: string; reason: string; created_at: string; current: boolean }>;
  refund_review_generation_current: boolean; uncovered_cancellation_receipts: number;
  providers: Array<{ key: string; name: string }>;
}

export interface ProviderSettingCard {
  key: string; name: string; display_name: string; logo: string; description: string;
  register_placeholder: string; requires_passphrase: boolean; enabled: boolean;
  uid: string; register_url: string; currencies: string[]; api_key_mask: string;
  has_secret: boolean; has_passphrase: boolean; poll_interval: number;
  lookback_buffer: number; verify_label: string; save_label: string;
}

export interface SettingsData {
  base: AdminBase; has_saved: boolean; updated_at: string; pending_notify_count: number;
  can_rotate_token: boolean; known_currencies: string[]; provider_cards: ProviderSettingCard[];
  delays_joined: string; bepusdt_key_mask: string; collection_on: boolean;
  provider_order: string[]; provider_names: Record<string, string>; provider_logos: Record<string, string>;
  checkout_note: string; bepusdt_reselect: boolean;
  order: { expire_minutes: number; amount_step: string; max_offset: number; min_amount: string; slot_grace_seconds: number; amount_precision: number };
  notify: {
    retry_delays: string; max_attempts: number; timeout_seconds: number;
    telegram_enabled?: boolean; telegram_bot_token_mask?: string; telegram_has_token?: boolean;
    telegram_chat_id?: string; telegram_api_base?: string;
  };
  admin: { username: string; path: string; store_url: string };
}

export interface IntegrationData {
  base: AdminBase; base_url: string; token_mask: string; token: string;
  pending_notify_count: number; can_rotate_token: boolean;
}

export interface AdminLoginData { next: string; error: string; site_name: string }
export interface AdminErrorData { base: AdminBase; error: string }
export interface ActionResponse { ok: boolean; warn?: boolean; message?: string; redirect?: string; relogin?: boolean }
