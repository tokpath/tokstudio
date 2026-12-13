type TransitionWorkspace = { transition?: { state: string } | null } | undefined;

// Mirrors the server's channel command boundary. Read permissions and record
// ownership remain independent; this only removes unavailable business actions.
export function canRunOperatorAction(workspace: TransitionWorkspace, path: string): boolean {
  if (!workspace?.transition) return true;
  const tail=path.split("/operators/")[1]?.split("/").slice(1).join("/").split("?")[0];
  if (!tail) return true;
  const parts=tail.split("/"), resource=parts[0], action=parts.length>1?parts.at(-1):"";
  if (["pricing","model-pools","marketing","commissions","gifts","branding","channel-themes","domains","mail","exits","business-status","takeovers","partner-keys"].includes(resource)) return false;
  if (resource==="atg") return action==="resolve" || workspace.transition.state!=="completed" && (action==="receive" || action==="payouts");
  if (["customers","customer-context","requests"].includes(resource)) return workspace.transition.state!=="completed";
  if (resource==="notifications") return action==="read" || action==="read-all";
  return true;
}
