import type { ApprovalAnswer, ApprovalRequest } from "@hackl/core";

export interface ApproverOptions {
  autoApprove: boolean;
  // Interactive question hook (readline). Absent in non-interactive runs.
  ask?: (question: string) => Promise<string>;
}

// Build the approval callback the Session/tool runner calls before a gated
// action (commands, non-git workspaces, MCP tools). Non-interactive runs
// default-deny unless --yes was passed.
export function createApprover(options: ApproverOptions): (request: ApprovalRequest) => Promise<ApprovalAnswer> {
  return async (request) => {
    if (options.autoApprove) {
      return request.unsandboxed !== true;
    }
    if (!options.ask) {
      return false;
    }
    const warning = request.risky ? "WARNING: " : "";
    if (request.prefix && request.scopes?.length) {
      const prompt = `\n${warning}${request.title}\n${request.detail}\n`
        + `[y] once  [s] "${request.prefix}" for this session  [a] "${request.prefix}" always  [N] no: `;
      const answer = (await options.ask(prompt)).trim().toLowerCase();
      if (answer === "s" || answer === "session") return { approved: true, scope: "session" };
      if (answer === "a" || answer === "always") return { approved: true, scope: "always" };
      return answer === "y" || answer === "yes" ? { approved: true, scope: "once" } : false;
    }
    const prompt = `\n${warning}${request.title}\n${request.detail}\n${request.approveLabel}/${request.denyLabel}? [y/N] `;
    const answer = (await options.ask(prompt)).trim().toLowerCase();
    return answer === "y" || answer === "yes";
  };
}
