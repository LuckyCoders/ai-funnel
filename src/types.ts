// Subscription providers have sign-in, quotas and routing. Custom connections
// forward to an OpenAI-compatible service with API keys and have none of those.
export type Subscription = "codex" | "claude";
export type Provider = Subscription | "custom";
export const providers: Subscription[] = ["codex", "claude"];
export const providerNames: Record<Provider, string> = {
  codex: "Codex",
  claude: "Claude",
  custom: "Custom",
};
export interface Quota {
  label: string;
  remaining: number | null;
  resetsAt: string | null;
}
export interface Billing {
  amount: number;
  currency: string;
  interval: "month" | "year";
  // Any past or upcoming charge date (YYYY-MM-DD); later payments repeat from it.
  anchor: string;
}
export interface Account {
  proxyAddress?: string;
  id: string;
  name: string;
  email: string;
  plan: string;
  planTier?: string;
  status: string;
  quotas: Quota[];
  quotaError?: string;
  billing?: Billing;
  resetCredits?: {
    available: number;
    applicable: number | null;
    checkedAt?: string;
    error?: string;
    ineligible?: string;
    items?: {
      id: string;
      status: string;
      expires_at?: string;
      resets_left?: number;
      kind?: "session" | "weekly" | "fable" | "full";
      attempt?: { at: string; result: string; error?: string };
    }[];
  };
}
export interface PublicConnection {
  proxyAddress?: string;
  id: string;
  provider: Provider;
  name: string;
  enabled: boolean;
  accounts: Account[];
  // Paused and kept for history; excluded from pools, totals and routing.
  archivedAccounts: Account[];
  models: string[];
  syncedAt: string | null;
  error: string | null;
  createdAt: string;
  hasApiKey: boolean;
  hasManagementAccess: boolean;
  // Set on custom connections only.
  baseUrl?: string;
  wireApi?: "responses" | "chat_completions";
  supportsStreaming?: boolean;
  supportsNonStreaming?: boolean;
  supportsWebSockets?: boolean;
  providerId?: string;
  openCodeProviderId?: string;
  openCodePackage?: string;
  modelName?: string;
  modelContextWindow?: number;
  modelOutputLimit?: number;
}
export interface Grant {
  connectionId: string;
  accountIds: string[] | null;
  models: string[] | null;
  subscriptionOnly?: boolean;
  // Overrides the provider's routing setting for this key.
  routing?: Routing;
}
export interface PublicKey {
  id: string;
  name: string;
  prefix: string;
  enabled: boolean;
  archivedAt?: string | null;
  expiresAt: string | null;
  dailyLimit: number | null;
  maxRequestBodyMiB?: number | null;
  grants: Grant[];
  imported: boolean;
  createdAt: string;
  lastUsedAt: string | null;
  requestsToday: number;
  hasHubKey?: boolean;
  hubResets?: boolean;
  hubEmails?: boolean;
}
export interface RequestLog {
  id: string;
  at: string;
  connectionId: string;
  keyId: string;
  keyName?: string;
  model: string | null;
  status: number;
  durationMs: number;
  accountId?: string;
  accountName?: string;
  plan?: string;
  provider?: string;
  transport?: string;
  upstreamTransport?: string;
  ttftMs?: number;
  tokens?: Tokens;
  cost?: Cost;
  reasoning?: string;
  errorCode?: string;
}
export interface Tokens {
  input: number;
  cacheRead: number;
  cacheWrite: number;
  output: number;
  reasoning: number;
  unclassified: number;
  total: number;
}
export interface Cost {
  min: number;
  max: number;
  input: number;
  cacheRead: number;
  cacheWrite: number;
  output: number;
  reasoning: number;
  priced: boolean;
  // A rough upper bound for a request that reported no usage.
  estimate?: number;
  model?: string;
  tier?: string;
  version?: string;
  note?: string;
}
export interface UsageTotals {
  tokens: Tokens;
  cost: Cost;
  requests: number;
  unpriced: number;
  // How many of the unpriced requests carry an estimate.
  estimated?: number;
}
export type AccountUsage = Record<string, Record<string, UsageTotals>>;
export interface DailyUsage extends UsageTotals {
  day: string;
  hour?: string;
  provider: string;
}
export const routingStrategies = {
  capacity_weighted: "Capacity weighted",
  relative_availability: "Relative availability",
  usage_weighted: "Usage weighted",
  round_robin: "Round robin",
  fill_first: "Fill first",
  sequential_drain: "Sequential drain",
  reset_drain: "Reset drain",
  single_account: "Single account",
  priority: "Priority order",
} as const;
export type RoutingStrategy = keyof typeof routingStrategies;
export interface Routing {
  strategy: RoutingStrategy;
  stickySessions: boolean;
  preferEarlierReset: boolean;
  resetWindow: "primary" | "secondary";
  power: number;
  topK: number;
  accountId?: string;
  order?: string[];
}
export interface Settings {
  autoUseResets: boolean;
  hasHubKey: boolean;
  routing?: Record<Subscription, Routing>;
}
