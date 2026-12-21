// Pure helpers for the Clause GA v3 contract, shared by the Studio UI and tests.

export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

const READ_ONLY_PATCH_PATHS = new Set(["pipeline.tts.model"]);
const VARIABLE_BOOLEAN_FIELDS = new Set(["extract", "required"]);
const PIPELINE_STAGES = new Set(["asr", "llm", "tts", "mllm", "avatar"]);

export function mergePatch(
  previous: unknown,
  next: Record<string, unknown>,
  path: string[] = [],
): Record<string, unknown> {
  const patch: Record<string, unknown> = { ...next };
  if (!isRecord(previous)) return patch;
  const location = path.join(".");
  if (location === "pipeline" && previous.mode !== next.mode) return patch;
  const inVariable = path.length === 2 && path[0] === "variables";
  for (const [key, value] of Object.entries(previous)) {
    if (key === "credential") continue;
    const childPath = [...path, key];
    if (READ_ONLY_PATCH_PATHS.has(childPath.join("."))) continue;
    const nextValue = next[key];
    if (!(key in next)) {
      if (value === null || value === undefined) continue;
      patch[key] =
        inVariable && VARIABLE_BOOLEAN_FIELDS.has(key) ? false : null;
    } else if (isRecord(value) && isRecord(nextValue)) {
      patch[key] = mergePatch(value, nextValue, childPath);
    }
  }
  return patch;
}

function deepEqual(a: unknown, b: unknown): boolean {
  if (Object.is(a, b)) return true;
  if (typeof a !== typeof b || a === null || b === null) return false;
  if (Array.isArray(a) || Array.isArray(b)) {
    if (!Array.isArray(a) || !Array.isArray(b) || a.length !== b.length) return false;
    return a.every((item, index) => deepEqual(item, b[index]));
  }
  if (typeof a === "object") {
    const recA = a as Record<string, unknown>;
    const recB = b as Record<string, unknown>;
    const keysA = Object.keys(recA);
    const keysB = Object.keys(recB);
    if (keysA.length !== keysB.length) return false;
    return keysA.every(
      (key) => Object.prototype.hasOwnProperty.call(recB, key) && deepEqual(recA[key], recB[key]),
    );
  }
  return false;
}

// Build a minimal JSON merge patch by diffing only the form-managed baseline
// snapshot against the edited form body, preserving untouched server fields
// (such as `pipeline.llm.tools`, `mcp_servers`, `turn_detection`, `silence_config`).
export function diffAgentPatch(
  baseline: Record<string, unknown>,
  next: Record<string, unknown>,
  path: string[] = [],
): Record<string, unknown> {
  const location = path.join(".");
  const stage = path.length === 2 && path[0] === "pipeline" && PIPELINE_STAGES.has(path[1]);
  const inVariable = path.length === 2 && path[0] === "variables";

  if (
    location === "pipeline" &&
    baseline.mode !== undefined &&
    next.mode !== undefined &&
    baseline.mode !== next.mode
  ) {
    return mergePatch(baseline, next, path);
  }
  if (
    stage &&
    baseline.vendor !== undefined &&
    next.vendor !== undefined &&
    baseline.vendor !== next.vendor
  ) {
    const stagePatch = mergePatch(baseline, next, path);
    if (location === "pipeline.tts") delete stagePatch.model;
    if (isRecord(stagePatch.credential) && stagePatch.credential.mode === "managed") {
      stagePatch.credential = { mode: "managed" };
    }
    return stagePatch;
  }

  const sanitizedNext =
    location === "" && (!isRecord(next.pipeline) || Object.keys(next.pipeline).length === 0)
      ? Object.fromEntries(Object.entries(next).filter(([key]) => key !== "pipeline"))
      : next;

  const patch: Record<string, unknown> = {};
  for (const [key, rawNext] of Object.entries(sanitizedNext)) {
    const childPath = [...path, key];
    if (READ_ONLY_PATCH_PATHS.has(childPath.join("."))) continue;
    const nextVal =
      stage && key === "credential" && isRecord(rawNext) && rawNext.mode === "managed"
        ? { mode: "managed" }
        : rawNext;
    if (!(key in baseline)) {
      patch[key] = nextVal;
    } else if (deepEqual(baseline[key], nextVal)) {
      continue;
    } else if (isRecord(baseline[key]) && isRecord(nextVal) && !(stage && key === "credential")) {
      const nested = diffAgentPatch(baseline[key] as Record<string, unknown>, nextVal, childPath);
      if (Object.keys(nested).length > 0) patch[key] = nested;
    } else {
      patch[key] = nextVal;
    }
  }

  for (const [key, oldVal] of Object.entries(baseline)) {
    if (stage && key === "credential") continue;
    const childPath = [...path, key];
    if (READ_ONLY_PATCH_PATHS.has(childPath.join("."))) continue;
    if (location === "" && key === "pipeline") continue;
    if (!(key in sanitizedNext)) {
      if (oldVal === null || oldVal === undefined) continue;
      patch[key] = inVariable && VARIABLE_BOOLEAN_FIELDS.has(key) ? false : null;
    }
  }

  if (location === "" && "pipeline" in patch && (!isRecord(patch.pipeline) || Object.keys(patch.pipeline).length === 0)) {
    delete patch.pipeline;
  }
  return patch;
}

export function sessionMatchesAgent(
  session: { agent_id?: string | null; agent_name?: string; labels?: Record<string, string> },
  agentId: string | undefined,
  agentName: string,
): boolean {
  // Explicit null marks an ephemeral session; never fall back to name matching.
  if (session.agent_id !== undefined) return Boolean(agentId) && session.agent_id === agentId;
  if (session.labels?.agent_id) return Boolean(agentId) && session.labels.agent_id === agentId;
  return Boolean(agentName) && session.agent_name === agentName;
}
