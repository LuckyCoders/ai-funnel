// Custom connections: OpenAI-compatible upstreams called with upstream keys,
// the credentials each service issued. "API key" always means a client key.
import {
  useEffect,
  useState,
  type ComponentProps,
  type FormEvent,
} from "react";
import { HugeiconsIcon as Icon } from "@hugeicons/react";
import {
  Add01Icon,
  ArrowRight01Icon,
  ArrowUpRight01Icon,
  Delete02Icon,
  PauseIcon,
  PlayIcon,
  Refresh01Icon,
} from "@hugeicons/core-free-icons";
import type { AccountUsage, DailyUsage, PublicConnection } from "./types.ts";
import { api } from "./api.ts";
import { compact, usageCostLabel, UsageMetrics } from "./metrics.tsx";
import { usePreferences } from "./preferences.ts";
import { usageForDisplay } from "./usage-data.ts";
import { Dialog, ErrorMessage, ProviderIcon } from "./ui.tsx";
import { PrivateText } from "./privacy.tsx";
import { cn } from "@/lib/utils";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/components/ui/collapsible";
import { DialogFooter } from "@/components/ui/dialog";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { Textarea } from "@/components/ui/textarea";

const wireApis = {
  responses: "OpenAI Responses",
  chat_completions: "OpenAI Chat Completions",
};
export const wireApiName = (c: PublicConnection) =>
  wireApis[c.wireApi ?? "responses"];

// Client configs for the Setup tab. Codex only speaks the Responses API.
export function customSnippets(c: PublicConnection, base: string) {
  const responses = c.wireApi !== "chat_completions";
  const model = c.models[0] ?? "YOUR_MODEL_ID";
  const codexId = c.providerId || "ai-funnel";
  const openCodeId = c.openCodeProviderId || "ai-funnel";
  // OpenCode needs both limits or neither.
  const limit = c.modelContextWindow &&
    c.modelOutputLimit && {
      context: c.modelContextWindow,
      output: c.modelOutputLimit,
    };
  const openCode = {
    $schema: "https://opencode.ai/config.json",
    model: `${openCodeId}/${model}`,
    provider: {
      [openCodeId]: {
        npm:
          c.openCodePackage ||
          (responses ? "@ai-sdk/openai" : "@ai-sdk/openai-compatible"),
        name: c.name,
        options: { baseURL: base, apiKey: "{env:AI_FUNNEL_KEY}" },
        models: Object.fromEntries(
          c.models.map((id) => [
            id,
            {
              name: (id === model && c.modelName) || id,
              ...(limit ? { limit } : {}),
            },
          ]),
        ),
      },
    },
  };
  const codex = [
    `model_provider = "${codexId}"`,
    `model = ${JSON.stringify(model)}`,
    ...(c.modelContextWindow
      ? [`model_context_window = ${c.modelContextWindow}`]
      : []),
    "",
    `[model_providers.${codexId}]`,
    `name = ${JSON.stringify(c.name)}`,
    `base_url = "${base}"`,
    'wire_api = "responses"',
    `usage_url = "${base}/usage/me"`,
    'env_key = "AI_FUNNEL_KEY"',
    "requires_openai_auth = false",
    `supports_websockets = ${!!c.supportsWebSockets}`,
  ].join("\n");
  return [
    ...(responses ? [{ label: "Codex config.toml", text: codex }] : []),
    {
      label: "OpenCode opencode.json",
      text: JSON.stringify(openCode, null, 2),
    },
  ];
}

export function CustomConnections({
  connections,
  busy,
  onAction,
  onManage,
  onRemove,
  onSaved,
}: {
  connections: PublicConnection[];
  busy: string;
  onAction: (id: string, task: () => Promise<unknown>) => Promise<void>;
  onManage: (connection: PublicConnection) => void;
  onRemove: (connection: PublicConnection) => void;
  onSaved: () => Promise<void>;
}) {
  // true adds a connection; a connection edits it.
  const [form, setForm] = useState<PublicConnection | true | null>(null);
  return (
    <section
      aria-label="Custom providers"
      className="flex min-w-0 flex-col gap-3"
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="text-sm font-medium text-muted-foreground">
          Custom
          <span className="font-normal">
            {" "}
            · OpenAI-compatible services, called with your upstream keys
          </span>
        </h2>
        <Button variant="outline" size="sm" onClick={() => setForm(true)}>
          <Icon icon={Add01Icon} data-icon="inline-start" />
          Add custom provider
        </Button>
      </div>
      {connections.length > 0 && (
        <div className="grid min-w-0 gap-4 xl:grid-cols-2">
          {connections.map((c) => (
            <Card
              key={c.id}
              size="sm"
              role="region"
              aria-label={`${c.name} connection`}
            >
              <CardHeader>
                <CardTitle
                  className={cn("min-w-0", !c.enabled && "opacity-50")}
                >
                  <span className="flex items-center gap-3">
                    <ProviderIcon provider="custom" />
                    <span className="min-w-0 wrap-anywhere">
                      <PrivateText>{c.name}</PrivateText>
                    </span>
                  </span>
                </CardTitle>
                {!c.enabled && (
                  <CardAction>
                    <Badge variant="secondary">Paused</Badge>
                  </CardAction>
                )}
              </CardHeader>
              <CardContent>
                <div
                  className={cn(
                    "flex flex-wrap items-center gap-x-5 gap-y-1 text-sm",
                    !c.enabled && "opacity-50",
                  )}
                >
                  <span>
                    <strong className="font-medium">{c.accounts.length}</strong>{" "}
                    <span className="text-muted-foreground">
                      {c.accounts.length === 1
                        ? "upstream key"
                        : "upstream keys"}
                    </span>
                  </span>
                  <span>
                    <strong className="font-medium">{c.models.length}</strong>{" "}
                    <span className="text-muted-foreground">models</span>
                  </span>
                  <span className="min-w-0 truncate text-muted-foreground">
                    <PrivateText whole>{c.baseUrl ?? ""}</PrivateText>
                  </span>
                </div>
              </CardContent>
              <CardFooter className="flex-wrap justify-between gap-3">
                <Button variant="outline" size="sm" onClick={() => onManage(c)}>
                  Manage
                  <Icon icon={ArrowUpRight01Icon} data-icon="inline-end" />
                </Button>
                <div className="flex items-center gap-1">
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => setForm(c)}
                  >
                    Edit
                  </Button>
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    aria-label={`Refresh ${c.name} models`}
                    disabled={!!busy}
                    onClick={() =>
                      void onAction(c.id, () =>
                        api(`/connections/${c.id}/sync`, "POST"),
                      )
                    }
                  >
                    {busy === c.id ? (
                      <Spinner />
                    ) : (
                      <Icon icon={Refresh01Icon} />
                    )}
                  </Button>
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    aria-label={`${c.enabled ? "Pause" : "Resume"} ${c.name}`}
                    disabled={!!busy}
                    onClick={() =>
                      void onAction(c.id, () =>
                        api(`/connections/${c.id}`, "PATCH", {
                          enabled: !c.enabled,
                        }),
                      )
                    }
                  >
                    <Icon icon={c.enabled ? PauseIcon : PlayIcon} />
                  </Button>
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    aria-label={`Remove ${c.name}`}
                    onClick={() => onRemove(c)}
                  >
                    <Icon icon={Delete02Icon} />
                  </Button>
                </div>
              </CardFooter>
            </Card>
          ))}
        </div>
      )}
      {form && (
        <CustomConnectionForm
          connection={form === true ? undefined : form}
          onClose={() => setForm(null)}
          onSaved={onSaved}
        />
      )}
    </section>
  );
}

export function CustomUsageOverview({
  connections,
  usage,
}: {
  connections: PublicConnection[];
  usage?: AccountUsage;
}) {
  const includeEstimatedUsage = usePreferences(
    (state) => state.includeEstimatedUsage,
  );
  return (
    <div className="flex min-w-0 flex-col gap-5">
      {connections.map((c) => (
        <Card
          key={c.id}
          size="sm"
          role="region"
          aria-label={`${c.name} usage`}
          className="min-w-0"
        >
          <CardHeader>
            <CardTitle>
              <span className="flex min-w-0 items-center gap-2">
                <ProviderIcon provider="custom" small />
                <span className="min-w-0 wrap-anywhere">
                  <PrivateText>{c.name}</PrivateText>
                </span>
                {!c.enabled && <Badge variant="secondary">Paused</Badge>}
              </span>
            </CardTitle>
            <CardDescription>
              {wireApiName(c)} · {c.models.length}{" "}
              {c.models.length === 1 ? "model" : "models"}
            </CardDescription>
          </CardHeader>
          <CardContent className="min-w-0">
            <div className="min-w-0 overflow-hidden rounded-xl border">
              <Table
                aria-label={`${c.name} upstream keys`}
                className="table-fixed"
              >
                <TableHeader>
                  <TableRow>
                    <TableHead className="whitespace-normal wrap-anywhere">
                      Upstream key
                    </TableHead>
                    <TableHead className="w-32 text-right whitespace-normal wrap-anywhere">
                      API-equivalent cost
                    </TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {c.accounts.map((account) => {
                    const totals = usageForDisplay(
                      usage?.[c.id]?.[account.id],
                      includeEstimatedUsage,
                    );
                    const requests = totals?.requests ?? 0;
                    return (
                      <TableRow key={account.id}>
                        <TableCell className="whitespace-normal wrap-anywhere">
                          <div className="flex flex-col gap-1">
                            <span className="flex flex-wrap items-center gap-2">
                              <PrivateText>{account.name}</PrivateText>
                              <Badge variant="secondary">
                                {c.enabled && account.status === "active"
                                  ? "Active"
                                  : "Paused"}
                              </Badge>
                            </span>
                            <span className="text-xs text-muted-foreground tabular-nums">
                              {compact(requests)}{" "}
                              {requests === 1 ? "request" : "requests"} ·{" "}
                              {compact(totals?.tokens.total ?? 0)} tokens
                            </span>
                          </div>
                        </TableCell>
                        <TableCell className="text-right whitespace-normal wrap-anywhere tabular-nums">
                          <div className="flex flex-col gap-1">
                            <span>{usageCostLabel(totals)}</span>
                            {!!totals?.unpriced && (
                              <span className="text-xs text-muted-foreground">
                                {totals.unpriced} unpriced
                              </span>
                            )}
                          </div>
                        </TableCell>
                      </TableRow>
                    );
                  })}
                </TableBody>
              </Table>
            </div>
          </CardContent>
          <CardFooter className="text-xs text-muted-foreground">
            All time ·{" "}
            {includeEstimatedUsage
              ? "Including incomplete usage"
              : "Reported usage only"}{" "}
            · API-equivalent USD
          </CardFooter>
        </Card>
      ))}
    </div>
  );
}

function CustomConnectionForm({
  connection: c,
  onClose,
  onSaved,
}: {
  connection?: PublicConnection;
  onClose: () => void;
  onSaved: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [clearProxy, setClearProxy] = useState(false);
  const [wireApi, setWireApi] = useState(c?.wireApi ?? "responses");
  const [streaming, setStreaming] = useState(c?.supportsStreaming ?? true);
  const [nonStreaming, setNonStreaming] = useState(
    c?.supportsNonStreaming ?? true,
  );
  const [websockets, setWebsockets] = useState(c?.supportsWebSockets ?? false);
  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const text = Object.fromEntries(new FormData(e.currentTarget)) as Record<
      string,
      string
    >;
    setBusy(true);
    setError("");
    try {
      await api(
        c ? `/connections/${c.id}` : "/connections",
        c ? "PATCH" : "POST",
        {
          ...text,
          clearProxy,
          ...(c ? {} : { provider: "custom" }),
          wireApi,
          supportsStreaming: streaming,
          supportsNonStreaming: nonStreaming,
          supportsWebSockets:
            websockets && wireApi === "responses" && streaming,
          models: [text.models],
          modelContextWindow: Number(text.modelContextWindow) || 0,
          modelOutputLimit: Number(text.modelOutputLimit) || 0,
        },
      );
      await onSaved();
      onClose();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const input = (
    name: string,
    label: string,
    props: ComponentProps<typeof Input> = {},
    description?: string,
  ) => (
    <Field>
      <FieldLabel htmlFor={`custom-${name}`}>{label}</FieldLabel>
      <Input id={`custom-${name}`} name={name} disabled={busy} {...props} />
      {description && <FieldDescription>{description}</FieldDescription>}
    </Field>
  );
  return (
    <Dialog
      title={c ? `Edit ${c.name}` : "Add custom provider"}
      description="Requests are forwarded unchanged to an OpenAI-compatible service, using a key that service issued you."
      onClose={onClose}
    >
      <form onSubmit={submit} className="flex flex-col gap-6">
        <FieldGroup>
          {input(
            "baseUrl",
            "Base URL",
            {
              type: "url",
              required: true,
              defaultValue: c?.baseUrl,
              placeholder: "https://api.example.com/v1",
            },
            "The URL its clients normally use, usually ending in /v1.",
          )}
          {input(
            "name",
            "Name",
            { defaultValue: c?.name, maxLength: 80 },
            c ? undefined : "Optional. Defaults to the host name.",
          )}
          <Collapsible className="group/advanced flex flex-col gap-6">
            <CollapsibleTrigger className="-mx-2 flex items-center gap-2 self-start rounded-xl px-2 py-1 text-sm outline-none hover:bg-muted/50 focus-visible:ring-2 focus-visible:ring-ring">
              <Icon
                icon={ArrowRight01Icon}
                size={14}
                className="shrink-0 text-muted-foreground transition-transform group-data-open/advanced:rotate-90"
              />
              <span className="text-muted-foreground">Advanced settings</span>
            </CollapsibleTrigger>
            {/* Kept mounted so closed fields are still submitted. */}
            <CollapsibleContent keepMounted className="data-closed:hidden">
              <FieldGroup>
                {input(
                  "proxyUrl",
                  "SOCKS5 proxy",
                  {
                    type: "password",
                    autoComplete: "off",
                    placeholder:
                      c?.proxyAddress || "socks5h://user:password@host:port",
                    disabled: busy || clearProxy,
                  },
                  c?.proxyAddress
                    ? `Configured at ${c.proxyAddress}. Leave empty to keep it.`
                    : "Optional. Used by accounts without their own proxy.",
                )}
                {c?.proxyAddress && (
                  <Field orientation="horizontal">
                    <Checkbox
                      id="clear-connection-proxy"
                      checked={clearProxy}
                      onCheckedChange={(value) => setClearProxy(!!value)}
                    />
                    <FieldLabel htmlFor="clear-connection-proxy">
                      Remove saved proxy
                    </FieldLabel>
                  </Field>
                )}
                <Field>
                  <FieldLabel htmlFor="custom-wire-api">API</FieldLabel>
                  <Select
                    value={wireApi}
                    onValueChange={(v) => v && setWireApi(v)}
                    disabled={busy}
                  >
                    <SelectTrigger id="custom-wire-api" className="w-full">
                      <SelectValue>{wireApis[wireApi]}</SelectValue>
                    </SelectTrigger>
                    <SelectContent>
                      {Object.entries(wireApis).map(([value, label]) => (
                        <SelectItem key={value} value={value}>
                          {label}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                  <FieldDescription>
                    The one API this connection serves. Codex needs Responses.
                  </FieldDescription>
                </Field>
                <FieldSet className="gap-3">
                  <FieldLegend variant="label">Request modes</FieldLegend>
                  <FieldDescription>
                    Turn one off only when the service rejects it. Those
                    requests then fail here with a clear error.
                  </FieldDescription>
                  {(
                    [
                      ["Streaming", streaming, setStreaming],
                      ["Non-streaming", nonStreaming, setNonStreaming],
                    ] as const
                  ).map(([label, checked, set]) => (
                    <Field key={label} orientation="horizontal">
                      <Checkbox
                        id={`custom-${label}`}
                        checked={checked}
                        onCheckedChange={(next) => set(next === true)}
                        disabled={busy}
                      />
                      <FieldContent>
                        <FieldLabel htmlFor={`custom-${label}`}>
                          {label}
                        </FieldLabel>
                      </FieldContent>
                    </Field>
                  ))}
                </FieldSet>
                <Field>
                  <div className="flex items-center gap-2">
                    <Checkbox
                      id="custom-websockets"
                      checked={
                        websockets && wireApi === "responses" && streaming
                      }
                      onCheckedChange={(next) => setWebsockets(next === true)}
                      disabled={busy || wireApi !== "responses" || !streaming}
                    />
                    <FieldLabel htmlFor="custom-websockets">
                      WebSockets
                    </FieldLabel>
                  </div>
                  <FieldDescription>
                    Enable when the upstream supports Responses over WebSocket.
                    Requires streaming. Existing connections stay on HTTP/SSE
                    until enabled.
                  </FieldDescription>
                </Field>
                <Field>
                  <FieldLabel htmlFor="custom-models">Models</FieldLabel>
                  <Textarea
                    id="custom-models"
                    name="models"
                    defaultValue={c?.models.join("\n")}
                    disabled={busy}
                    className="funnel-scrollbar max-h-40 overflow-y-auto font-mono"
                  />
                  <FieldDescription>
                    One model ID per line. Leave empty to read the list from the
                    service.
                  </FieldDescription>
                </Field>
                <FieldSet className="gap-3">
                  <FieldLegend variant="label">Client snippets</FieldLegend>
                  <FieldDescription>
                    These only change the configs shown under Manage, Setup.
                  </FieldDescription>
                  <FieldGroup className="sm:flex-row">
                    {input("providerId", "Codex provider ID", {
                      defaultValue: c?.providerId,
                      placeholder: "ai-funnel",
                    })}
                    {input("openCodeProviderId", "OpenCode provider ID", {
                      defaultValue: c?.openCodeProviderId,
                      placeholder: "ai-funnel",
                    })}
                  </FieldGroup>
                  {input("openCodePackage", "OpenCode npm package", {
                    defaultValue: c?.openCodePackage,
                    placeholder:
                      wireApi === "responses"
                        ? "@ai-sdk/openai"
                        : "@ai-sdk/openai-compatible",
                  })}
                  {input("modelName", "Display name of the first model", {
                    defaultValue: c?.modelName,
                    maxLength: 120,
                  })}
                  <FieldGroup className="sm:flex-row">
                    {input("modelContextWindow", "Context window", {
                      type: "number",
                      min: 0,
                      defaultValue: c?.modelContextWindow || undefined,
                      placeholder: "Tokens",
                    })}
                    {input("modelOutputLimit", "Output limit", {
                      type: "number",
                      min: 0,
                      defaultValue: c?.modelOutputLimit || undefined,
                      placeholder: "Tokens",
                    })}
                  </FieldGroup>
                </FieldSet>
              </FieldGroup>
            </CollapsibleContent>
          </Collapsible>
          {error && <ErrorMessage>{error}</ErrorMessage>}
        </FieldGroup>
        <DialogFooter>
          <Button type="button" variant="outline" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" disabled={busy}>
            {busy && <Spinner data-icon="inline-start" />}
            {c ? "Save" : "Add provider"}
          </Button>
        </DialogFooter>
      </form>
    </Dialog>
  );
}

// The Upstream keys tab of a custom connection's Manage dialog.
export function CustomAccountsPanel({
  connection: c,
  onSaved,
}: {
  connection: PublicConnection;
  onSaved: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [editing, setEditing] = useState<
    PublicConnection["accounts"][number] | null
  >(null);
  const [clearAccountProxy, setClearAccountProxy] = useState(false);
  async function run(task: () => Promise<unknown>) {
    setBusy(true);
    setError("");
    try {
      await task();
      await onSaved();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const path = (id: string) =>
    `/connections/${c.id}/accounts/${encodeURIComponent(id)}`;
  return (
    <div className="flex flex-col gap-5 pt-2">
      <div className="flex flex-col" aria-label="Manage upstream keys">
        {c.accounts.map((account) => (
          <div
            key={account.id}
            className="flex flex-wrap items-center justify-between gap-3 border-b py-3"
          >
            <p
              className={cn(
                "min-w-0 font-medium wrap-anywhere",
                account.status !== "active" && "opacity-50",
              )}
            >
              <PrivateText>{account.name}</PrivateText>
            </p>
            <div className="flex items-center gap-1">
              <Button
                variant="outline"
                size="sm"
                disabled={busy}
                onClick={() => {
                  setClearAccountProxy(false);
                  setEditing(account);
                }}
              >
                Edit key
              </Button>
              {account.status !== "active" && (
                <Badge variant="secondary">Paused</Badge>
              )}
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={`${account.status === "active" ? "Pause" : "Resume"} ${account.name}`}
                disabled={busy}
                onClick={() =>
                  void run(() =>
                    api(path(account.id), "PATCH", {
                      enabled: account.status !== "active",
                    }),
                  )
                }
              >
                <Icon
                  icon={account.status === "active" ? PauseIcon : PlayIcon}
                />
              </Button>
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={`Remove ${account.name}`}
                disabled={busy}
                onClick={() => void run(() => api(path(account.id), "DELETE"))}
              >
                <Icon icon={Delete02Icon} />
              </Button>
            </div>
          </div>
        ))}
      </div>
      <form
        className="flex flex-col gap-4"
        onSubmit={(e) => {
          e.preventDefault();
          const form = e.currentTarget;
          void run(async () => {
            await api(
              `/connections/${c.id}/accounts`,
              "POST",
              Object.fromEntries(new FormData(form)),
            );
            form.reset();
          });
        }}
      >
        <FieldGroup className="sm:flex-row">
          <Field>
            <FieldLabel htmlFor="custom-account-name">Name</FieldLabel>
            <Input
              id="custom-account-name"
              name="name"
              maxLength={80}
              required
              disabled={busy}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="custom-account-key">Upstream key</FieldLabel>
            <Input
              id="custom-account-key"
              name="apiKey"
              type="password"
              autoComplete="off"
              required
              disabled={busy}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="custom-account-proxy">SOCKS5 proxy</FieldLabel>
            <Input
              id="custom-account-proxy"
              name="proxyUrl"
              type="password"
              autoComplete="off"
              placeholder="Inherit connection proxy"
              disabled={busy}
            />
          </Field>
        </FieldGroup>
        <FieldDescription>
          Requests rotate through the active keys. A client key can be limited
          to some of them.
        </FieldDescription>
        <Button
          type="submit"
          variant="outline"
          className="self-start"
          disabled={busy}
        >
          {busy && <Spinner data-icon="inline-start" />}
          Add upstream key
        </Button>
      </form>
      {editing && (
        <Dialog title={`Edit ${editing.name}`} onClose={() => setEditing(null)}>
          <form
            className="flex flex-col gap-5"
            onSubmit={(event) => {
              event.preventDefault();
              const fields = Object.fromEntries(
                new FormData(event.currentTarget),
              );
              void run(async () => {
                await api(path(editing.id), "PATCH", {
                  ...fields,
                  clearProxy: clearAccountProxy,
                });
                setEditing(null);
              });
            }}
          >
            <FieldGroup>
              <Field>
                <FieldLabel htmlFor="edit-upstream-name">Name</FieldLabel>
                <Input
                  id="edit-upstream-name"
                  name="name"
                  defaultValue={editing.name}
                  maxLength={80}
                  required
                  disabled={busy}
                />
              </Field>
              <Field>
                <FieldLabel htmlFor="edit-upstream-key">
                  Replace upstream key
                </FieldLabel>
                <Input
                  id="edit-upstream-key"
                  name="apiKey"
                  type="password"
                  autoComplete="off"
                  disabled={busy}
                />
                <FieldDescription>
                  Leave empty to keep the saved key.
                </FieldDescription>
              </Field>
              <Field>
                <FieldLabel htmlFor="edit-upstream-proxy">
                  SOCKS5 proxy
                </FieldLabel>
                <Input
                  id="edit-upstream-proxy"
                  name="proxyUrl"
                  type="password"
                  autoComplete="off"
                  disabled={busy || clearAccountProxy}
                  placeholder={
                    editing.proxyAddress || "Inherit connection proxy"
                  }
                />
                <FieldDescription>
                  {editing.proxyAddress
                    ? `Configured at ${editing.proxyAddress}. Leave empty to keep it.`
                    : "Empty inherits the connection proxy."}
                </FieldDescription>
              </Field>
              {editing.proxyAddress && (
                <Field orientation="horizontal">
                  <Checkbox
                    id="clear-account-proxy"
                    checked={clearAccountProxy}
                    onCheckedChange={(value) => setClearAccountProxy(!!value)}
                  />
                  <FieldLabel htmlFor="clear-account-proxy">
                    Use connection proxy
                  </FieldLabel>
                </Field>
              )}
            </FieldGroup>
            <DialogFooter>
              <Button type="submit" disabled={busy}>
                {busy && <Spinner />}Save
              </Button>
            </DialogFooter>
          </form>
        </Dialog>
      )}
      {error && <ErrorMessage>{error}</ErrorMessage>}
    </div>
  );
}

export function ConnectionUsage({
  connection,
}: {
  connection: PublicConnection;
}) {
  const [usage, setUsage] = useState<{
    daily: Record<string, DailyUsage>;
    hourly: Record<string, DailyUsage>;
    trackingAt?: string;
  }>();
  const [error, setError] = useState("");
  useEffect(() => {
    let current = true;
    api<NonNullable<typeof usage>>(`/connections/${connection.id}/usage`)
      .then((value) => {
        if (current) {
          setUsage(value);
          setError("");
        }
      })
      .catch((error: Error) => {
        if (current) setError(error.message);
      });
    return () => {
      current = false;
    };
  }, [connection]);
  if (error) return <ErrorMessage>{error}</ErrorMessage>;
  return (
    <div className="flex flex-col gap-3">
      <UsageMetrics
        daily={usage?.daily}
        hourly={usage?.hourly}
        connections={[connection]}
        resets={false}
      />
      {usage?.trackingAt && !usage.trackingAt.startsWith("0001-") && (
        <p className="text-xs text-muted-foreground">
          Recorded since{" "}
          {new Date(usage.trackingAt).toLocaleDateString(undefined, {
            timeZone: "UTC",
          })}{" "}
          (UTC)
        </p>
      )}
    </div>
  );
}
