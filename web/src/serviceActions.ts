import { api } from "./api";

export type DeployOptions = { no_cache?: true; rehearse?: true };

export const startDeploy = async (path: string, options: DeployOptions = {}) =>
  (await api<{ deploy_id: string }>("POST", path + "/deploys", { commit: "", ...options })).deploy_id;
