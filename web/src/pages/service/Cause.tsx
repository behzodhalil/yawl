import { linkVariants } from "@cloudflare/kumo";
import { Link } from "../../ui";

const NO_STORAGE = /\s*backup storage is not set: run yawl server storage set\.?/i;

export const saysNoStorage = (text: string) => NO_STORAGE.test(text);

export function Cause({ text, muted = true }: { text: string; muted?: boolean }) {
  const className = muted ? "text-kumo-subtle" : undefined;
  if (!saysNoStorage(text)) return <span className={className}>{text}</span>;
  const rest = text.replace(NO_STORAGE, "").trim();
  return <span className={className}>{rest && `${rest} `}Backup storage is not set. <Link className={linkVariants({ variant: "inline" })} to="/settings/storage">Set up storage</Link></span>;
}
