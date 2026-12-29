import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import Ajv from 'ajv'
import addFormats from 'ajv-formats'
import { parse } from 'yaml'

const spec = parse(readFileSync(new URL('../../api/openapi.yaml', import.meta.url), 'utf8'))
assert.equal(spec.openapi, '3.0.3')
const ajv = new Ajv()
ajv.addKeyword('components')
addFormats(ajv)

function request(path, method) {
  const schema = spec.paths[path][method].requestBody.content['application/json'].schema
  return ajv.compile({ ...schema, components: spec.components })
}

test('OpenAPI 3.0 nullable user deadlines use a single string type', () => {
  const { RecoveryImport, AccessPolicyChange, Users } = spec.components.schemas
  for (const schema of [RecoveryImport, AccessPolicyChange, Users.properties.users.items]) {
    const { type, nullable } = schema.properties.expiresAt
    assert.equal(type, 'string')
    assert.equal(nullable, true)
  }
})

const put = request('/api/v1/users/{name}', 'put')
const rotate = request('/api/v1/users/{name}/rotate', 'post')
const uuid = '11111111-2222-4333-8444-555555555555'
const deadline = '2030-01-01T10:00:00Z'
const ordinary = { enabled: true, expectedRevision: 0 }
const creation = { ...ordinary, expectedRevision: 1, uuid }
const recoveryImport = { policyRevision: 1, expiresAt: null, forceHold: false, expiryEnforced: false }
const policy = { revision: 2, expiresAt: null, renew: false }
const recovery = { holdId: uuid, controllerUtc: deadline, clockSynchronized: true }
const rotation = { uuid, expectedRevision: 1 }

test('PUT accepts legacy revision zero and requires a positive revision for recovery import', () => {
  assert.ok(put(ordinary))
  assert.ok(put({ ...creation, recoveryImport }))
  assert.ok(put({ ...creation, recoveryImport: { ...recoveryImport, expiresAt: deadline } }))
  assert.ok(put({ ...creation, recoveryImport: { ...recoveryImport, policyRevision: 0 } }))
  assert.equal(put({ ...creation, expectedRevision: 0, recoveryImport }), false)
  assert.equal(put({ ...ordinary, expectedRevision: 1, recoveryImport }), false)
  assert.equal(put({ ...creation, recoveryImport, accessPolicy: policy }), false)
  for (const expiresAt of ['2030-01-01T10:00:00+02:00', '2030-01-01T10:00:00+00:00', 'badZ']) {
    assert.equal(put({ ...creation, recoveryImport: { ...recoveryImport, expiresAt } }), false)
  }
  assert.equal(put({ ...creation, recoveryImport: { ...recoveryImport, policyRevision: 0, expiresAt: deadline } }), false)
})

test('PUT allows ordinary policy changes and requires renewal to release a hold', () => {
  assert.ok(put({ ...ordinary, accessPolicy: policy }))
  assert.ok(put({ ...ordinary, accessPolicy: { ...policy, renew: true, recovery } }))
  assert.ok(put({ ...ordinary, accessPolicy: { ...policy, renew: true, expiresAt: deadline } }))
  assert.equal(put({ ...ordinary, accessPolicy: { ...policy, recovery } }), false)
  assert.equal(put({ ...ordinary, accessPolicy: { ...policy, expiresAt: '2030-01-01T10:00:00+02:00' } }), false)
})

test('POST rotate accepts only ordinary non-renewing policy changes', () => {
  assert.ok(rotate(rotation))
  assert.ok(rotate({ ...rotation, accessPolicy: policy }))
  assert.ok(rotate({ ...rotation, accessPolicy: { ...policy, expiresAt: deadline } }))
  assert.equal(rotate({ ...rotation, accessPolicy: { ...policy, renew: true } }), false)
  assert.equal(rotate({ ...rotation, accessPolicy: { ...policy, renew: true, recovery } }), false)
  assert.equal(rotate({ ...rotation, accessPolicy: { ...policy, recovery } }), false)
  assert.equal(rotate({ ...rotation, recoveryImport }), false)
  assert.equal(rotate({ ...rotation, expectedRevision: 0 }), false)
})
