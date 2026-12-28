import { execFile } from "node:child_process";
import { readFileSync } from "node:fs";
import { promisify } from "node:util";
import { Plugin, Skill } from "@opencode/plugin";
import { Tool } from "@opencode/plugin/effect";

const execFileAsync = promisify(execFile);

export const DEFAULT_ANDROID_TOOL_PREFIXES = ["android_", "mcp_android_use_", "tools.android."];

const EVENT_TYPES = [
  "session.idle",
  "session.deleted",
  "session.archived",
  "session.execution.failed",
  "session.execution.interrupted",
] as const;

const SKILL_FALLBACK = `---
name: android-use
description: Drive Android devices via the android-use MCP server and coordinate per-device leases.
---

Use the android MCP tools (devices, snapshot, screenshot, tap, type, swipe, key, launch, packages,
notifications, system_info, settings, files, shell) and android_lease tools (status, enqueue,
yield, release, handoff) to drive Android devices safely across Antigravity and OpenCode.
`;

export interface CommandResult {
  stdout: string;
  stderr: string;
}

export interface AndroidUsePluginOptions {
  binary?: string;
  toolPrefixes?: string[];
  runCommand?: (binary: string, args: string[]) => Promise<CommandResult>;
}

export function isAndroidToolName(
  toolName: string,
  prefixes: string[] = DEFAULT_ANDROID_TOOL_PREFIXES,
): boolean {
  if (toolName.startsWith("android_lease")) {
    return false;
  }
  return prefixes.some((prefix) => toolName.startsWith(prefix));
}

function loadSkillContent(): string {
  try {
    return readFileSync(new URL("../skills/android-use/SKILL.md", import.meta.url), "utf8");
  } catch {
    return SKILL_FALLBACK;
  }
}

async function defaultRunCommand(binary: string, args: string[]): Promise<CommandResult> {
  const { stdout, stderr } = await execFileAsync(binary, args, {
    timeout: 20_000,
    maxBuffer: 4 * 1024 * 1024,
  });
  return { stdout, stderr };
}

function extractDeviceArg(input: unknown): string {
  if (typeof input === "object" && input !== null) {
    const rec = input as Record<string, unknown>;
    if (typeof rec.device === "string" && rec.device.trim()) {
      return rec.device.trim();
    }
  }
  return "";
}

async function resolveRootSessionID(
  sessionID: string,
  getSession?: (args: { sessionID: string }) => Promise<unknown>,
): Promise<string> {
  if (!getSession) {
    return sessionID;
  }
  let current = sessionID;
  const visited = new Set<string>([current]);
  for (let depth = 0; depth < 8; depth++) {
    try {
      const info = (await getSession({ sessionID: current })) as Record<string, unknown> | null;
      const parentID = typeof info?.parentID === "string" ? info.parentID : "";
      if (!parentID || visited.has(parentID)) {
        break;
      }
      visited.add(parentID);
      current = parentID;
    } catch {
      break;
    }
  }
  return current;
}

export function createAndroidUsePlugin(overrides: AndroidUsePluginOptions = {}) {
  const binary = overrides.binary ?? process.env.ANDROID_USE_BIN ?? "android-use";
  const runCmd = overrides.runCommand ?? defaultRunCommand;

  return Plugin.define({
    id: "android-use",
    async setup(ctx) {
      const prefixes = overrides.toolPrefixes ?? DEFAULT_ANDROID_TOOL_PREFIXES;
      const registrations: Array<{ dispose: () => Promise<void> }> = [];
      const getSession = ctx.session?.get ? ctx.session.get.bind(ctx.session) : undefined;

      const beforeReg = await ctx.tool.hook("execute.before", async (event) => {
        if (!isAndroidToolName(event.tool, prefixes)) {
          return;
        }
        const rootID = await resolveRootSessionID(event.sessionID, getSession);
        const args = [
          "hook",
          "pre",
          "--agent",
          "opencode",
          "--session",
          event.sessionID,
          "--root-session",
          rootID,
          "--tool",
          event.tool,
        ];
        const dev = extractDeviceArg((event as { input?: unknown }).input);
        if (dev) {
          args.push("--device", dev);
        }
        try {
          const { stdout } = await runCmd(binary, args);
          const trimmed = stdout.trim();
          if (!trimmed) {
            return;
          }
          const parsed = JSON.parse(trimmed) as { decision?: string; reason?: string };
          if (parsed.decision === "deny") {
            throw new Tool.Error({
              message: parsed.reason ?? "Android device lease is busy.",
            });
          }
        } catch (err) {
          if (err instanceof Tool.Error) {
            throw err;
          }
          // Fail open if the lease binary is temporarily unavailable.
        }
      });
      registrations.push(beforeReg);

      const afterReg = await ctx.tool.hook("execute.after", async (event) => {
        if (!isAndroidToolName(event.tool, prefixes)) {
          return;
        }
        const rootID = await resolveRootSessionID(event.sessionID, getSession);
        const args = [
          "hook",
          "renew",
          "--agent",
          "opencode",
          "--session",
          event.sessionID,
          "--root-session",
          rootID,
          "--tool",
          event.tool,
        ];
        const dev = extractDeviceArg((event as { input?: unknown }).input);
        if (dev) {
          args.push("--device", dev);
        }
        try {
          await runCmd(binary, args);
        } catch {
          // Best-effort renewal.
        }
      });
      registrations.push(afterReg);

      const controller = new AbortController();
      const runEvents = async () => {
        try {
          for await (const event of ctx.event.subscribe({
            types: [...EVENT_TYPES],
            signal: controller.signal,
          })) {
            if (controller.signal.aborted) {
              break;
            }
            const raw = event as {
              location?: { directory?: string };
              data?: { sessionID?: string };
            };
            const eventDir = raw.location?.directory;
            if (eventDir && ctx.location?.directory && eventDir !== ctx.location.directory) {
              continue;
            }
            const sessionID = raw.data?.sessionID;
            if (!sessionID) {
              continue;
            }
            const rootID = await resolveRootSessionID(sessionID, getSession);
            try {
              await runCmd(binary, [
                "hook",
                "stop",
                "--agent",
                "opencode",
                "--session",
                sessionID,
                "--root-session",
                rootID,
              ]);
            } catch {
              // Best-effort release; TTL still reaps expired locks.
            }
          }
        } catch {
          // Aborted during shutdown or unload.
        }
      };
      void runEvents();

      const runLeaseTool = async (args: string[]) => {
        try {
          const { stdout } = await runCmd(binary, ["lease", ...args]);
          return { content: stdout.trim() || "{}" };
        } catch (err) {
          return {
            content: `Error: ${err instanceof Error ? err.message : String(err)}`,
            metadata: { ok: false },
          };
        }
      };

      const toolReg = await ctx.tool.transform((editor) => {
        editor.namespace({
          name: "android_lease",
          description: "Coordinate per-device Android leases across Antigravity and OpenCode.",
        });
        const options = { namespace: "android_lease", codemode: true };

        editor.add({
          name: "status",
          description: "Show pruned Android device lease state, reservations, and waiter queues.",
          input: {
            type: "object",
            properties: { device: { type: "string" } },
            additionalProperties: false,
          },
          options,
          execute: async (input) => {
            const dev = extractDeviceArg(input);
            const args = ["status"];
            if (dev) args.push("--device", dev);
            return runLeaseTool(args);
          },
        });

        editor.add({
          name: "enqueue",
          description: "Join the FIFO waiter queue for an Android device.",
          input: {
            type: "object",
            properties: {
              device: { type: "string" },
              note: { type: "string" },
            },
            additionalProperties: false,
          },
          options,
          execute: async (input, context) => {
            const rec = (input ?? {}) as Record<string, unknown>;
            const rootID = await resolveRootSessionID(context.sessionID, getSession);
            const args = [
              "enqueue",
              "--peer",
              `opencode:${rootID}`,
              "--session",
              context.sessionID,
            ];
            if (typeof rec.device === "string" && rec.device) args.push("--device", rec.device);
            if (typeof rec.note === "string" && rec.note) args.push("--note", rec.note);
            return runLeaseTool(args);
          },
        });

        editor.add({
          name: "yield",
          description: "Remove your session from an Android device waiter queue or reservation.",
          input: {
            type: "object",
            properties: { device: { type: "string" } },
            additionalProperties: false,
          },
          options,
          execute: async (input, context) => {
            const dev = extractDeviceArg(input);
            const rootID = await resolveRootSessionID(context.sessionID, getSession);
            const args = ["yield", "--peer", `opencode:${rootID}`, "--session", context.sessionID];
            if (dev) args.push("--device", dev);
            return runLeaseTool(args);
          },
        });

        editor.add({
          name: "release",
          description: "Release your active Android device lease early and promote waiters[0].",
          input: {
            type: "object",
            properties: {
              device: { type: "string" },
              force: { type: "boolean" },
            },
            additionalProperties: false,
          },
          options,
          execute: async (input, context) => {
            const rec = (input ?? {}) as Record<string, unknown>;
            const rootID = await resolveRootSessionID(context.sessionID, getSession);
            const args = [
              "release",
              "--peer",
              `opencode:${rootID}`,
              "--session",
              context.sessionID,
            ];
            if (typeof rec.device === "string" && rec.device) args.push("--device", rec.device);
            if (rec.force === true) args.push("--force");
            return runLeaseTool(args);
          },
        });

        editor.add({
          name: "handoff",
          description: "Release your Android device lease and reserve it for target peer.",
          input: {
            type: "object",
            properties: {
              target: { type: "string", description: "Target peer as <agent:id>" },
              device: { type: "string" },
              graceSeconds: { type: "integer", minimum: 5, maximum: 300 },
              force: { type: "boolean" },
            },
            required: ["target"],
            additionalProperties: false,
          },
          options,
          execute: async (input, context) => {
            const rec = (input ?? {}) as Record<string, unknown>;
            const rootID = await resolveRootSessionID(context.sessionID, getSession);
            const args = [
              "handoff",
              "--peer",
              `opencode:${rootID}`,
              "--session",
              context.sessionID,
            ];
            if (typeof rec.device === "string" && rec.device) args.push("--device", rec.device);
            if (typeof rec.graceSeconds === "number") {
              args.push("--grace", String(Math.floor(rec.graceSeconds)));
            }
            if (rec.force === true) args.push("--force");
            args.push(String(rec.target ?? ""));
            return runLeaseTool(args);
          },
        });
      });
      registrations.push(toolReg);

      const skillReg = await ctx.skill.transform((editor) => {
        editor.add({
          id: Skill.ID.make("android-use"),
          name: Skill.Name.make("android-use"),
          description:
            "Drive Android devices via android-use MCP tools (UI snapshots, screenshots, UTF-8 text entry, system cleanup, wireless ADB, and per-device leases).",
          autoinvoke: true,
          path: "/plugin/android-use/SKILL.md" as unknown as typeof editor extends {
            add(skill: infer S): void;
          }
            ? S extends { path: infer P }
              ? P
              : never
            : never,
          content: loadSkillContent(),
        });
      });
      registrations.push(skillReg);

      return async () => {
        controller.abort();
        for (const registration of registrations) {
          try {
            await registration.dispose();
          } catch {
            // Ignore unload errors.
          }
        }
      };
    },
  });
}

export default createAndroidUsePlugin();
