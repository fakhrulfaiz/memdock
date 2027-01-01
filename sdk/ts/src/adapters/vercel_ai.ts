/**
 * Opt-in Vercel AI SDK & Mastra tool descriptors backed by memdock (zero extra dependencies).
 * Pass directly into `generateText({ tools: createMemdockTools(client, scope) })` or wrap with your schema helper.
 */

import type { Memdock, Scope } from "../index.ts";

export interface MemdockToolDef<TArgs = Record<string, unknown>, TResult = unknown> {
  description: string;
  parameters: Record<string, unknown>;
  execute: (args: TArgs) => Promise<TResult>;
}

export function createMemdockTools(client: Memdock, scope?: Scope): Record<string, MemdockToolDef<any, any>> {
  return {
    remember: {
      description: "Store a durable fact, preference, or procedural rule in memdock.",
      parameters: {
        type: "object",
        properties: {
          content: { type: "string", description: "Memory text to store" },
          categories: { type: "array", items: { type: "string" } },
          importance: { type: "number" },
        },
        required: ["content"],
      },
      execute: (args: { content: string; categories?: string[]; importance?: number }) =>
        client.remember(args.content, {
          categories: args.categories,
          importance: args.importance,
          scope,
        }),
    },
    recall: {
      description: "Search hybrid memory (BM25 + Vector + Graph PPR) for relevant context.",
      parameters: {
        type: "object",
        properties: {
          query: { type: "string" },
          limit: { type: "number" },
          category: { type: "string" },
        },
        required: ["query"],
      },
      execute: (args: { query: string; limit?: number; category?: string }) =>
        client.recall(args.query, {
          scope,
          limit: args.limit ?? 5,
          category: args.category,
        }),
    },
    update_memory: {
      description: "Update an existing memory in place while recording audit history.",
      parameters: {
        type: "object",
        properties: {
          id: { type: "string" },
          content: { type: "string" },
        },
        required: ["id", "content"],
      },
      execute: (args: { id: string; content: string }) => client.update(args.id, { content: args.content }),
    },
    forget: {
      description: "Soft-expire an obsolete memory by ID.",
      parameters: {
        type: "object",
        properties: { id: { type: "string" } },
        required: ["id"],
      },
      execute: (args: { id: string }) => client.forget(args.id),
    },
    block_get: {
      description: "Read one pinned working block by label, or list all working blocks.",
      parameters: {
        type: "object",
        properties: { label: { type: "string" } },
      },
      execute: async (args: { label?: string }) =>
        args.label ? [await client.getBlock(args.label, scope)] : client.listBlocks(scope),
    },
    block_set: {
      description: "Create or update a pinned working block.",
      parameters: {
        type: "object",
        properties: {
          label: { type: "string" },
          content: { type: "string" },
        },
        required: ["label", "content"],
      },
      execute: (args: { label: string; content: string }) =>
        client.setBlock(args.label, args.content, { scope }),
    },
  };
}
