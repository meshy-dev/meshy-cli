/**
 * resize — https://docs.meshy.ai/en/api/resize
 *
 * Standalone model resizing (extracted from remesh by Meshy in May 2026).
 * Exactly one sizing mode per task.
 */

import { Option } from "commander";
import { parseBool, parseNumber } from "../internal/flags.js";
import { UsageError } from "../internal/errors.js";
import { buildResourceCommand, type ResourceCommandSpec } from "../internal/task-command.js";

const spec: ResourceCommandSpec = {
  name: "resize",
  description:
    "Resize a 3D model to real-world dimensions — set a target height, a longest-side " +
    "length, or let AI estimate the real size",
  create: {
    description: "Create a resize task",
    configure(cmd) {
      return cmd
        .option("--input-task-id <id>", "source Meshy task id (takes priority over --model-url)")
        .option("--model-url <src>", "3D model: an http(s) URL (.glb/.gltf/.obj/.fbx/.stl) or a local .glb/.gltf file — the API takes inline uploads as glTF only, so host .stl/.obj/.fbx at a URL")
        .option("--resize-height <m>", "target height in meters (one sizing mode required)", parseNumber)
        .option("--resize-longest-side <m>", "target longest dimension in meters", parseNumber)
        .option("--auto-size <bool>", "AI-estimate the real-world size", parseBool)
        .addOption(
          new Option("--origin-at <where>", "bottom (default) | center").choices(["bottom", "center"]),
        );
    },
    toPayload(opts) {
      return {
        input_task_id: opts.inputTaskId,
        model_url: opts.modelUrl,
        resize_height: opts.resizeHeight,
        resize_longest_side: opts.resizeLongestSide,
        auto_size: opts.autoSize,
        origin_at: opts.originAt,
      };
    },
    validatePayload(payload) {
      const { input_task_id, model_url, auto_size } = payload;
      const hasSource = (value: unknown): boolean => typeof value === "string" && value.trim().length > 0;
      if (!hasSource(input_task_id) && !hasSource(model_url)) {
        throw new UsageError("provide --input-task-id or --model-url");
      }
      const dimensions = ["resize_height", "resize_longest_side"] as const;
      const modes = [...dimensions, "auto_size"].filter((key) => payload[key] !== undefined);
      if (modes.length !== 1) {
        throw new UsageError(
          "provide exactly one sizing mode: --resize-height, --resize-longest-side, or --auto-size true",
        );
      }
      for (const key of dimensions) {
        const value = payload[key];
        if (value !== undefined && (typeof value !== "number" || !Number.isFinite(value) || value <= 0)) {
          throw new UsageError(`${key} must be a finite number greater than 0`);
        }
      }
      if (auto_size !== undefined && auto_size !== true) {
        throw new UsageError("auto_size must be true to select automatic sizing");
      }
    },
  },
  endpointOf: (c) => c.resize,
};

export const resizeCommand = buildResourceCommand(spec);
