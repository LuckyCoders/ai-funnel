import { useEffect, useState } from "react";
import type { PublicKey } from "./types";
import { api } from "./api";
import { CopyButton, ErrorMessage } from "./ui";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";

export function KeyWidgetAccess({
  clientKey,
  origin,
  onSaved,
}: {
  clientKey: PublicKey;
  origin: string;
  onSaved: () => Promise<void>;
}) {
  const [hasLink, setHasLink] = useState(clientKey.hasWidget ?? false);
  const [link, setLink] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  useEffect(
    () => setHasLink(clientKey.hasWidget ?? false),
    [clientKey.hasWidget],
  );
  const expired =
    !!clientKey.expiresAt && Date.parse(clientKey.expiresAt) <= Date.now();
  async function change(issue: boolean) {
    setBusy(true);
    setError("");
    try {
      const result = await api<{ path?: string }>(
        `/keys/${clientKey.id}/widget-token`,
        issue ? "POST" : "DELETE",
      );
      setHasLink(issue);
      setLink(result.path ? new URL(result.path, origin).href : "");
      await onSaved();
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <section
      aria-label="Usage widget"
      className="flex flex-col gap-4 border-t px-5 py-6 sm:px-7"
    >
      <div className="flex flex-col gap-1">
        <h3 className="text-sm font-medium">Usage widget</h3>
        <p className="text-sm text-muted-foreground">
          A read-only link for this key's budgets and usage. Normal, Mini and
          transparent OBS layouts, with adjustable refresh and update latency.
        </p>
        <p className="text-xs text-muted-foreground">
          Anyone with the link can view usage and model names, but cannot send
          requests or access credentials. Regenerating immediately revokes the
          old link.
        </p>
      </div>
      {link && (
        <div className="flex flex-col gap-2">
          <Input
            aria-label="Widget link"
            value={link}
            readOnly
            onFocus={(event) => event.target.select()}
          />
          <div className="flex flex-wrap items-center gap-2">
            <CopyButton
              value={link}
              label="Copy widget link"
              onError={setError}
            />
            <Button
              size="sm"
              variant="outline"
              render={
                <a href={link} target="_blank" rel="noreferrer noopener" />
              }
            >
              Open widget
            </Button>
          </div>
          <p className="text-xs text-muted-foreground">
            Copy this link now. Its secret is stored only as a hash and cannot
            be shown again.
          </p>
        </div>
      )}
      {!link && hasLink && (
        <p className="text-sm text-muted-foreground">
          A widget link is active. Regenerate it if you no longer have your
          copy.
        </p>
      )}
      <div className="flex flex-wrap gap-2">
        <Button
          size="sm"
          disabled={busy || expired}
          onClick={() => void change(true)}
        >
          {busy
            ? "Saving..."
            : hasLink
              ? "Regenerate widget link"
              : "Create widget link"}
        </Button>
        {hasLink && (
          <Button
            size="sm"
            variant="outline"
            disabled={busy}
            onClick={() => void change(false)}
          >
            Revoke link
          </Button>
        )}
      </div>
      {expired && (
        <p className="text-sm text-muted-foreground">
          Extend this key's expiration to create a link.
        </p>
      )}
      {error && <ErrorMessage>{error}</ErrorMessage>}
    </section>
  );
}
