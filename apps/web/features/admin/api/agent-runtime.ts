import type { AdminAgentRuntimeStatsDTO } from "@/features/admin/api/agent-runtime-types";
import { authedRequest } from "@/shared/api/authed-client";

export async function getAdminAgentRuntimeStats(
  accessToken: string,
  signal?: AbortSignal,
): Promise<AdminAgentRuntimeStatsDTO> {
  return authedRequest<AdminAgentRuntimeStatsDTO>(
    "/api/v1/admin/agent-runtime/stats",
    {
      method: "GET",
      accessToken,
      signal,
    },
    true,
  );
}
