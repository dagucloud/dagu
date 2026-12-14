// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  BuiltinToolName,
  CliAgentRun,
  EffortLevel,
  ModelProtocolName,
} from '@/api/v1/schema';
import type { CliProvider } from '@/lib/cliProviders';

const ALL_EFFORTS = [
  EffortLevel.low,
  EffortLevel.medium,
  EffortLevel.high,
  EffortLevel.xhigh,
  EffortLevel.max,
];

/**
 * The CLIs of a GET /cli-providers answer for the tests: claude with every
 * built-in tool and the MCP gateway; codex, whose write and edit turn on
 * only together, without the gateway; opencode and pi with neither; and
 * amp, a text agent on its own sign-in.
 */
export const CLI_PROVIDERS: CliProvider[] = [
  {
    name: 'amp',
    binary: 'amp',
    agentRun: CliAgentRun.text,
    protocols: [],
    agentRunKeys: [],
    builtinTools: [],
  },
  {
    name: 'claude',
    binary: 'claude',
    agentRun: CliAgentRun.driven,
    protocols: [
      { protocol: ModelProtocolName.anthropic_messages, efforts: ALL_EFFORTS },
    ],
    agentRunKeys: [
      'system',
      'dags',
      'max_tool_calls',
      'tools',
      'skills',
      'max_tool_iterations',
      'mcp_servers',
      'output_schema',
      'connection',
      'model',
      'effort',
    ],
    builtinTools: Object.values(BuiltinToolName).map((name) => ({
      name,
      together: [],
    })),
  },
  {
    name: 'codex',
    binary: 'codex',
    agentRun: CliAgentRun.driven,
    protocols: [
      { protocol: ModelProtocolName.openai_responses, efforts: ALL_EFFORTS },
    ],
    agentRunKeys: [
      'system',
      'dags',
      'max_tool_calls',
      'tools',
      'skills',
      'max_tool_iterations',
      'output_schema',
      'connection',
      'model',
      'effort',
    ],
    builtinTools: [
      { name: BuiltinToolName.write, together: [BuiltinToolName.edit] },
      { name: BuiltinToolName.edit, together: [BuiltinToolName.write] },
      { name: BuiltinToolName.shell, together: [] },
    ],
  },
  {
    name: 'opencode',
    binary: 'opencode',
    agentRun: CliAgentRun.driven,
    protocols: [
      { protocol: ModelProtocolName.anthropic_messages, efforts: ALL_EFFORTS },
      { protocol: ModelProtocolName.openai_chat, efforts: ALL_EFFORTS },
    ],
    agentRunKeys: ['system', 'connection', 'model', 'effort'],
    builtinTools: [],
  },
  {
    name: 'pi',
    binary: 'pi',
    agentRun: CliAgentRun.driven,
    protocols: [
      { protocol: ModelProtocolName.anthropic_messages, efforts: ALL_EFFORTS },
      { protocol: ModelProtocolName.openai_responses, efforts: ALL_EFFORTS },
      { protocol: ModelProtocolName.openai_chat, efforts: ALL_EFFORTS },
    ],
    agentRunKeys: ['system', 'connection', 'model', 'effort'],
    builtinTools: [],
  },
];
