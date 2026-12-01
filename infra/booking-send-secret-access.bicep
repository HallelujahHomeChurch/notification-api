targetScope = 'resourceGroup'

@secure()
@minLength(64)
@maxLength(64)
param operationsSendCredential string

resource vault 'Microsoft.KeyVault/vaults@2026-02-01' existing = {
  name: 'alive-notify-r56q6e5qwh5'
}

resource secret 'Microsoft.KeyVault/vaults/secrets@2026-02-01' = {
  parent: vault
  name: 'notification-operations-send-token'
  properties: {
    value: operationsSendCredential
  }
}

var readerNames = ['notification-api-identity', 'operations-api-runtime-identity']
resource identities 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' existing = [
  for name in readerNames: {
    name: name
  }
]
resource readers 'Microsoft.Authorization/roleAssignments@2022-04-01' = [
  for (name, i) in readerNames: {
    name: guid(secret.id, identities[i].id, 'read')
    scope: secret
    properties: {
      principalId: identities[i].properties.principalId
      principalType: 'ServicePrincipal'
      roleDefinitionId: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '4633458b-17de-408a-b874-0445c86b69e6')
    }
  }
]
