import { useState } from "react";
import { api } from "./api";
import type { PublicConnection } from "./types";
import { ErrorMessage } from "./ui";
import { Button } from "@/components/ui/button";
import {
  Field,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";

export function ConnectionRouting({
  connection,
  onSaved,
}: {
  connection: PublicConnection;
  onSaved: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  return (
    <form
      className="flex flex-col gap-5"
      onSubmit={(event) => {
        event.preventDefault();
        const values = new FormData(event.currentTarget);
        const limit = values.get("limit") as string;
        setBusy(true);
        setError("");
        void api(`/connections/${connection.id}/routing`, "PATCH", {
          weight: Number(values.get("weight")),
          maxConcurrentRequests: limit === "" ? null : Number(limit),
        })
          .then(onSaved)
          .catch((failure: Error) => setError(failure.message))
          .finally(() => setBusy(false));
      }}
    >
      <FieldGroup>
        <Field data-disabled={busy}>
          <FieldLabel htmlFor="connector-weight">Relative capacity</FieldLabel>
          <Input
            id="connector-weight"
            name="weight"
            type="number"
            min="0.01"
            max="1000"
            step="0.01"
            defaultValue={connection.connectorRouting?.weight || 1}
            required
            disabled={busy}
          />
          <FieldDescription>
            Key URLs compare active requests divided by this weight. A larger
            value gives this connector a greater share while requests overlap.
          </FieldDescription>
        </Field>
        <Field data-disabled={busy}>
          <FieldLabel htmlFor="connector-concurrency">
            Maximum concurrent requests
          </FieldLabel>
          <Input
            id="connector-concurrency"
            name="limit"
            type="number"
            min="1"
            max="100000"
            step="1"
            placeholder="No limit"
            defaultValue={
              connection.connectorRouting?.maxConcurrentRequests ?? ""
            }
            disabled={busy}
          />
          <FieldDescription>
            The limit is shared by all keys and direct connector URLs. Streams
            hold their slot until they end.
          </FieldDescription>
        </Field>
      </FieldGroup>
      <p className="text-sm text-muted-foreground">
        Upstream rate limits and availability failures trigger a cooldown for
        the affected model and upstream key. Requests already sent are not
        retried on another connector.
      </p>
      {error && <ErrorMessage>{error}</ErrorMessage>}
      <Button className="self-start" type="submit" disabled={busy}>
        {busy && <Spinner data-icon="inline-start" />}Save routing
      </Button>
    </form>
  );
}
