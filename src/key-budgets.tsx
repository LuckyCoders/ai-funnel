import { useState } from "react";
import { api } from "./api";
import { money } from "./metrics";
import { Dialog, ErrorMessage } from "./ui";
import { Button } from "@/components/ui/button";
import {
  Field,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { DialogFooter } from "@/components/ui/dialog";
import { Spinner } from "@/components/ui/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";

export interface PendingBudget {
  id: string;
  at: string;
  day: string;
  month: string;
  tokens: number;
  costMicros: number;
  unboundedTokens?: boolean;
  unboundedCost?: boolean;
}

export interface BudgetSettlement {
  estimated?: boolean;
  id: string;
  requestId: string;
  at: string;
  reason: string;
  tokens: number;
  costMicros: number;
}

export function BudgetReconciliation({
  keyId,
  pending,
  settlements,
  onSaved,
}: {
  keyId: string;
  pending: PendingBudget[];
  settlements: BudgetSettlement[];
  onSaved: () => void;
}) {
  const [selected, setSelected] = useState<PendingBudget>();
  const [operation, setOperation] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  if (!pending.length && !settlements.length) return null;
  const openSettlement = (item: PendingBudget) => {
    setSelected(item);
    setOperation(crypto.randomUUID());
    setError("");
  };
  return (
    <section
      aria-label="Budget reconciliation"
      className="@container/reconciliation flex min-w-0 flex-col gap-3"
    >
      <h3 className="text-sm font-medium">
        {pending.length ? "Unresolved usage" : "Budget settlements"}
      </h3>
      {pending.length > 0 && (
        <>
          <p className="text-sm text-muted-foreground">
            These requests have unknown token usage or costs. Verify the
            unresolved portion with the upstream before recording a final
            amount. Known usage remains charged. A failed request without usage
            is not automatically free; do not record zero unless the upstream
            confirms that no additional usage was billed.
          </p>
          <Table className="min-w-0">
            <TableHeader>
              <TableRow>
                <TableHead className="hidden @[32rem]/reconciliation:table-cell">
                  UTC day
                </TableHead>
                <TableHead>Reserved tokens</TableHead>
                <TableHead>Reserved USD</TableHead>
                <TableHead className="text-right">
                  <span className="sr-only">Actions</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {pending.map((item) => (
                <TableRow key={item.id}>
                  <TableCell
                    className="hidden @[32rem]/reconciliation:table-cell"
                    title={item.id}
                  >
                    {item.day || "Unknown day"}
                  </TableCell>
                  <TableCell>
                    {item.unboundedTokens
                      ? "Unknown"
                      : item.tokens.toLocaleString()}
                  </TableCell>
                  <TableCell>
                    {item.unboundedCost
                      ? "Unknown"
                      : money(item.costMicros / 1_000_000)}
                  </TableCell>
                  <TableCell className="text-right">
                    <Button
                      variant="outline"
                      size="sm"
                      className="shrink-0"
                      onClick={() => openSettlement(item)}
                    >
                      Settle usage
                    </Button>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </>
      )}
      {settlements.length > 0 && (
        <details className="text-sm">
          <summary className="cursor-pointer">
            Settlement history ({settlements.length})
          </summary>
          <div className="flex flex-col gap-3 pt-3">
            {settlements.slice(0, 20).map((item) => (
              <div key={item.id} className="flex flex-col gap-1">
                <p>
                  {item.estimated && "Estimated · "}
                  {new Date(item.at).toLocaleString()} ·{" "}
                  {item.tokens.toLocaleString()} tokens ·{" "}
                  {money(item.costMicros / 1_000_000)}
                </p>
                <p className="wrap-anywhere text-muted-foreground">
                  {item.reason}
                </p>
              </div>
            ))}
          </div>
        </details>
      )}
      {selected && (
        <Dialog
          title="Settle unresolved usage"
          description={`Request ${selected.id}, admitted ${selected.day} UTC. The final amount applies to that original day and month.`}
          onClose={() => {
            if (!busy) setSelected(undefined);
          }}
        >
          <form
            className="flex flex-col gap-5"
            onSubmit={(event) => {
              event.preventDefault();
              const fields = new FormData(event.currentTarget);
              const tokens = Number(fields.get("tokens"));
              const costMicros = Math.round(
                Number(fields.get("usd")) * 1_000_000,
              );
              if (
                !Number.isSafeInteger(tokens) ||
                tokens < 0 ||
                !Number.isSafeInteger(costMicros) ||
                costMicros < 0
              ) {
                setError(
                  "Enter nonnegative whole tokens and a valid USD amount.",
                );
                return;
              }
              setBusy(true);
              setError("");
              void api(`/keys/${keyId}/budgets/${selected.id}/settle`, "POST", {
                id: operation,
                tokens,
                costMicros,
                reason: fields.get("reason"),
              })
                .then(() => {
                  setSelected(undefined);
                  onSaved();
                })
                .catch((failure: Error) => setError(failure.message))
                .finally(() => setBusy(false));
            }}
          >
            <FieldGroup>
              <Field data-disabled={busy}>
                <FieldLabel htmlFor="settle-tokens">
                  Unresolved tokens to charge
                </FieldLabel>
                <Input
                  id="settle-tokens"
                  name="tokens"
                  type="number"
                  min="0"
                  max={Number.MAX_SAFE_INTEGER}
                  step="1"
                  required
                  disabled={busy}
                />
              </Field>
              <Field data-disabled={busy}>
                <FieldLabel htmlFor="settle-usd">
                  Unresolved estimated cost to charge (USD)
                </FieldLabel>
                <Input
                  id="settle-usd"
                  name="usd"
                  type="number"
                  min="0"
                  max="1000000000"
                  step="0.000001"
                  required
                  disabled={busy}
                />
              </Field>
              <Field data-disabled={busy}>
                <FieldLabel htmlFor="settle-reason">
                  Reason and verification
                </FieldLabel>
                <Textarea
                  id="settle-reason"
                  name="reason"
                  maxLength={1000}
                  required
                  disabled={busy}
                />
                <FieldDescription>
                  This creates a permanent audit record and releases the
                  remaining reservation. Later callbacks cannot charge this
                  request again.
                </FieldDescription>
              </Field>
            </FieldGroup>
            {error && <ErrorMessage>{error}</ErrorMessage>}
            <DialogFooter>
              <Button type="submit" disabled={busy}>
                {busy && <Spinner data-icon="inline-start" />}Record final usage
              </Button>
            </DialogFooter>
          </form>
        </Dialog>
      )}
    </section>
  );
}
