import type { AgentInfo } from '@/api/agent'
import { describe, expect, test } from 'bun:test'
import {
  certListScope,
  challengeMethodForNode,
  isHttp01Available,
  isStandaloneAgentInfo,
  verifyOnForNode,
} from '@/views/certificate/agentNode'

function agentInfo(overrides: Partial<AgentInfo> = {}): AgentInfo {
  return {
    agent_mode: true,
    agent_protocol: 2,
    version: 'dev',
    capabilities: ['acme'],
    ...overrides,
  }
}

describe('standalone agent detection', () => {
  test('accepts an agent that reports protocol 2 or newer', () => {
    expect(isStandaloneAgentInfo(agentInfo())).toBe(true)
    expect(isStandaloneAgentInfo(agentInfo({ agent_protocol: 3 }))).toBe(true)
  })

  test('keeps the legacy agent and the full instance on their own pages', () => {
    expect(isStandaloneAgentInfo(agentInfo({ agent_protocol: 1 }))).toBe(false)
    expect(isStandaloneAgentInfo(agentInfo({ agent_mode: false, agent_protocol: 0 }))).toBe(false)
  })

  test('treats unknown or missing info as not standalone', () => {
    expect(isStandaloneAgentInfo(undefined)).toBe(false)
    expect(isStandaloneAgentInfo(null)).toBe(false)
    expect(isStandaloneAgentInfo({
      agent_mode: true,
      agent_protocol: 0,
      version: 'dev',
      capabilities: null,
    })).toBe(false)
  })
})

describe('certificate list scope', () => {
  test('scopes the list to the selected standalone agent by default', () => {
    expect(certListScope(true, false)).toBe('node')
  })

  test('drops the scope when the operator asks for the full list', () => {
    expect(certListScope(true, true)).toBeUndefined()
  })

  test('never scopes the list of a full instance or a legacy agent', () => {
    expect(certListScope(false, false)).toBeUndefined()
    expect(certListScope(false, true)).toBeUndefined()
  })
})

describe('challenge method on a standalone agent', () => {
  test('disables node-side HTTP-01 and falls back to DNS-01', () => {
    expect(isHttp01Available(true)).toBe(false)
    expect(isHttp01Available(false)).toBe(true)
    expect(challengeMethodForNode('http01', true)).toBe('dns01')
    expect(challengeMethodForNode('dns01', true)).toBe('dns01')
  })

  test('leaves the method alone when HTTP-01 is required for an IP certificate', () => {
    expect(challengeMethodForNode('http01', true, true)).toBe('http01')
  })

  test('leaves the method of a full instance or a legacy agent alone', () => {
    expect(challengeMethodForNode('http01', false)).toBe('http01')
    expect(challengeMethodForNode('dns01', false)).toBe('dns01')
  })
})

describe('DNS validation place', () => {
  test('a standalone agent always validates on the controller', () => {
    expect(verifyOnForNode(undefined, true)).toBe('main')
    expect(verifyOnForNode('node', true)).toBe('main')
    expect(verifyOnForNode('main', true)).toBe('main')
  })

  test('other nodes keep the operator choice, defaulting to the controller', () => {
    expect(verifyOnForNode(undefined, false)).toBe('main')
    expect(verifyOnForNode('node', false)).toBe('node')
    expect(verifyOnForNode('main', false)).toBe('main')
  })
})
