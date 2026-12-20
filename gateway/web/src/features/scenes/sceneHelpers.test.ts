import { describe, expect, it } from "vitest";
import type { Policy, Scene } from "@/api/types";
import {
  diffPolicySnapshots,
  isSafeInternalReturnUrl,
  parseSessionTtlMinutes,
  validateDraftPolicy,
} from "./sceneHelpers";
import {
  POLICY_EXPORT_FORMAT,
  buildPolicyExportPayload,
  formatPolicyExportFilename,
  parsePolicyImportJSON,
} from "./PolicyImportExportDialog";

describe("parseSessionTtlMinutes", () => {
  it("accepts positive integer minutes and converts to exact seconds", () => {
    expect(parseSessionTtlMinutes("1")).toEqual({
      ok: true,
      minutes: 1,
      seconds: 60,
    });
    expect(parseSessionTtlMinutes(" 15 ")).toEqual({
      ok: true,
      minutes: 15,
      seconds: 900,
    });
  });

  it("strictly rejects decimals like 1.5, zero, negatives, and non-numeric inputs", () => {
    for (const bad of ["1.5", "0.5", "10.0", "0", "-5", "abc", ""]) {
      const res = parseSessionTtlMinutes(bad);
      expect(res.ok).toBe(false);
    }
  });
});

describe("validateDraftPolicy", () => {
  const baseScene: Scene = {
    id: "s1",
    name: "越狱防护场景",
    enabled: true,
    review_mode: "blocking",
    match: "any",
    action: "block",
    conditions: [{ question: "bypass_attempt", threshold: 0.65, record_only: false }],
    session_block_enabled: true,
    session_block_ttl_seconds: 900,
  };

  it("explicitly names the incomplete scene when TTL is decimal 1.5 or conditions are empty", () => {
    const emptyCondScene: Scene = {
      id: "s2",
      name: "空条件测试场景",
      enabled: true,
      review_mode: "blocking",
      match: "any",
      action: "block",
      conditions: [],
    };
    const result = validateDraftPolicy({
      scenes: [baseScene, emptyCondScene],
      blockMessage: "Request denied. {request_id}",
      ttlDraftById: { s1: "1.5" },
      policyEnabled: true,
      questions: [],
    });

    expect(result.valid).toBe(false);
    expect(result.sceneErrors.s1[0]).toContain("正整数分钟");
    expect(result.sceneErrors.s2[0]).toContain("至少需要配置 1 个触发条件");
    expect(
      result.summaryLines.some(
        (line) => line.includes("越狱防护场景") && line.includes("正整数分钟"),
      ),
    ).toBe(true);
    expect(
      result.summaryLines.some(
        (line) =>
          line.includes("空条件测试场景") && line.includes("至少需要配置 1 个触发条件"),
      ),
    ).toBe(true);
  });
});

describe("diffPolicySnapshots", () => {
  it("detects global switch, block message, added/removed/modified scenes and threshold changes", () => {
    const before: Policy = {
      enabled: true,
      review_api_enabled: false,
      block_message: "Request denied.",
      preview_chars: 200,
      retention_days: 30,
      scenes: [
        {
          id: "s1",
          name: "基础安全",
          enabled: true,
          review_mode: "blocking",
          match: "any",
          action: "block",
          conditions: [{ question: "violence", threshold: 0.7, record_only: false }],
        },
        {
          id: "s_old",
          name: "旧观察场景",
          enabled: true,
          review_mode: "non_blocking",
          match: "any",
          action: "allow",
          conditions: [{ question: "sexual", threshold: 2, record_only: true }],
        },
      ],
    };
    const after: Policy = {
      ...before,
      enabled: false,
      block_message: "Blocked {request_id}",
      scenes: [
        {
          id: "s1",
          name: "基础安全",
          enabled: true,
          review_mode: "blocking",
          match: "any",
          action: "block",
          conditions: [
            { question: "violence", threshold: 0.55, record_only: false },
            { question: "self_harm", threshold: 0.6, record_only: false },
          ],
        },
        {
          id: "s_new",
          name: "提示词注入防护",
          enabled: true,
          review_mode: "blocking",
          match: "any",
          action: "block",
          conditions: [{ question: "bypass_attempt", threshold: 0.65, record_only: false }],
        },
      ],
    };

    const diff = diffPolicySnapshots(before, after);
    expect(diff.topLevel.map((t) => t.field)).toEqual([
      "enabled",
      "block_message",
    ]);
    expect(diff.addedCount).toBe(1);
    expect(diff.removedCount).toBe(1);
    expect(diff.modifiedCount).toBe(1);
    const modified = diff.scenes.find((s) => s.id === "s1");
    expect(modified?.conditionChanges.length).toBe(2);
  });

  it("maps endpoint IDs to friendly names and unifies 可信凭证 / 审核 wording", () => {
    const before: Policy = {
      enabled: true,
      review_api_enabled: true,
      preview_chars: null,
      retention_days: null,
      trusted_key_idle_days: 30,
      scenes: [
        {
          id: "s1",
          name: "多协议基线",
          enabled: true,
          review_mode: "blocking",
          match: "any",
          action: "block",
          endpoints: ["openai_chat"],
          conditions: [{ question: "violence", threshold: 0.7, record_only: false }],
        },
      ],
    };
    const after: Policy = {
      ...before,
      trusted_key_idle_days: 90,
      scenes: [
        {
          ...before.scenes[0],
          review_mode: "non_blocking",
          endpoints: ["gemini", "openai_responses", "anthropic", "openai_images"],
        },
      ],
    };

    const diff = diffPolicySnapshots(before, after);
    expect(diff.topLevel[0].label).toBe("可信凭证闲置清理");
    const modified = diff.scenes.find((s) => s.id === "s1");
    expect(modified?.fieldChanges).toContain(
      "审核模式：阻塞审核 → 非阻塞审核",
    );
    expect(modified?.fieldChanges).toContain(
      "端点范围：OpenAI Chat → Anthropic Messages、Gemini、OpenAI Images、OpenAI Responses",
    );
  });
});

describe("isSafeInternalReturnUrl", () => {
  it("allows internal paths and rejects open redirects", () => {
    expect(isSafeInternalReturnUrl("/events?kind=hit")).toBe("/events?kind=hit");
    expect(isSafeInternalReturnUrl("//evil.com/phish")).toBeNull();
    expect(isSafeInternalReturnUrl("https://evil.com")).toBeNull();
    expect(isSafeInternalReturnUrl(null)).toBeNull();
  });
});

describe("Policy JSON Export & Import helpers", () => {
  it("formats filename as sael-policy-YYYYMMDD-HHmm.json and strips questions/updated_at", () => {
    const fixedDate = new Date(2026, 11, 20, 9, 5, 0); // local 2026-12-20 09:05
    expect(formatPolicyExportFilename(fixedDate)).toBe(
      "sael-policy-20261220-0905.json",
    );

    const payload = buildPolicyExportPayload(
      [
        {
          id: "s1",
          name: "  越狱防护  ",
          enabled: true,
          review_mode: "blocking",
          match: "any",
          action: "block",
          session_block_enabled: true,
          session_block_ttl_seconds: 900,
          conditions: [
            { question: "bypass_attempt", threshold: 0.65, record_only: false },
          ],
        },
      ],
      "Blocked {request_id}",
      { s1: "30" },
      fixedDate,
    );

    expect(payload.format).toBe(POLICY_EXPORT_FORMAT);
    expect(payload.exported_at).toBe(fixedDate.toISOString());
    expect(payload.block_message).toBe("Blocked {request_id}");
    expect(payload.scenes[0].name).toBe("越狱防护");
    expect(payload.scenes[0].session_block_ttl_seconds).toBe(1800);
    expect("questions" in (payload as Record<string, unknown>)).toBe(false);
    expect("updated_at" in (payload as Record<string, unknown>)).toBe(false);
  });

  it("validates import JSON strictly and normalizes legacy scenes via normalizeScene", () => {
    // Legacy scene missing review_mode with action=allow should normalize to non_blocking + record_only=true
    const legacyOk = parsePolicyImportJSON(
      JSON.stringify({
        format: "sael-policy-v1",
        updated_at: "2020-01-01T00:00:00Z",
        questions: [{ key: "violence", type: "noul", max: 1 }],
        scenes: [
          {
            id: "legacy_obs",
            name: "旧版观察场景",
            match: "any",
            action: "allow",
            session_block_enabled: true,
            conditions: [{ question: "violence", threshold: 0.7 }],
          },
        ],
        block_message: "Custom block {model}",
      }),
    );

    expect(legacyOk.ok).toBe(true);
    if (legacyOk.ok) {
      expect(legacyOk.data.hasBlockMessage).toBe(true);
      expect(legacyOk.data.blockMessage).toBe("Custom block {model}");
      expect(legacyOk.data.scenes).toHaveLength(1);
      expect(legacyOk.data.scenes[0].review_mode).toBe("non_blocking");
      expect(legacyOk.data.scenes[0].conditions[0].record_only).toBe(true);
      expect(legacyOk.data.scenes[0].session_block_enabled).toBe(false);
    }

    // Strict rejections
    expect(parsePolicyImportJSON("not-json").ok).toBe(false);
    expect(parsePolicyImportJSON("[]").ok).toBe(false);
    expect(parsePolicyImportJSON(JSON.stringify({ format: "unknown-v2", scenes: [] })).ok).toBe(false);
    expect(parsePolicyImportJSON(JSON.stringify({ scenes: "bad" })).ok).toBe(false);
    expect(
      parsePolicyImportJSON(
        JSON.stringify({
          scenes: [
            { id: "dup", name: "A", match: "any", action: "block", conditions: [] },
            { id: "dup", name: "B", match: "any", action: "block", conditions: [] },
          ],
        }),
      ).ok,
    ).toBe(false);
    expect(
      parsePolicyImportJSON(
        JSON.stringify({
          scenes: [
            {
              id: "s1",
              name: "Invalid cond",
              match: "any",
              action: "block",
              conditions: [{ question: "violence", threshold: "high" }],
            },
          ],
        }),
      ).ok,
    ).toBe(false);
    expect(
      parsePolicyImportJSON(
        JSON.stringify({
          scenes: [],
          block_message: 123,
        }),
      ).ok,
    ).toBe(false);
  });
});
