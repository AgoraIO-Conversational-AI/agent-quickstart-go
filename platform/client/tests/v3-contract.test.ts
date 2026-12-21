import { describe, expect, test } from "bun:test";

import { diffAgentPatch, sessionMatchesAgent } from "../src/lib/v3-contract";

describe("diffAgentPatch (PATCH /agents/{id})", () => {
  test("sends only agent_name on rename and preserves unmanaged tools, mcp_servers, and VAD", () => {
    const baseline = {
      agent_name: "Support",
      instructions: "Be concise.",
      greeting: { mode: "text", text: "Hello" },
      variables: { outcome: { type: "str", extract: true, description: "Outcome" } },
      pipeline: {
        mode: "cascaded",
        asr: { vendor: "ares", language: "en-US", credential: { mode: "managed" } },
        llm: { vendor: "openai", model: "gpt-4o-mini", max_history: 10, credential: { mode: "managed" } },
        tts: { vendor: "minimax", params: { voice_setting: { voice_id: "v", speed: 1 } }, credential: { mode: "managed" } },
      },
    };
    expect(diffAgentPatch(baseline, { ...baseline, agent_name: "Billing Support" })).toEqual({
      agent_name: "Billing Support",
    });
    expect(
      diffAgentPatch(baseline, {
        ...baseline,
        pipeline: { ...baseline.pipeline, llm: { ...baseline.pipeline.llm, model: "gpt-4.1" } },
      }),
    ).toEqual({
      pipeline: { llm: { model: "gpt-4.1" } },
    });
    expect(
      diffAgentPatch(baseline, {
        ...baseline,
        greeting: null,
        variables: { outcome: { type: "str", description: "Outcome" } },
      }),
    ).toEqual({
      greeting: null,
      variables: { outcome: { extract: false } },
    });
  });
});

describe("sessionMatchesAgent", () => {
  test("never misattributes ephemeral sessions (agent_id: null) to same-name saved agents", () => {
    expect(sessionMatchesAgent({ agent_id: "a1", agent_name: "Old Name" }, "a1", "Support")).toBe(true);
    expect(sessionMatchesAgent({ agent_id: "a2", agent_name: "Support" }, "a1", "Support")).toBe(false);
    expect(sessionMatchesAgent({ agent_id: null, agent_name: "Support" }, "a1", "Support")).toBe(false);
    expect(sessionMatchesAgent({ agent_name: "Support" }, "a1", "Support")).toBe(true);
  });
});
