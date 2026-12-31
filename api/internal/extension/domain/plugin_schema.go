package domain

// pluginSchemaV1 是 contracts/manifests/plugin.schema.json 的逐字节内嵌副本（schemaVersion 1）。
// 生产镜像不包含共享契约仓库目录，因此运行时校验不读取外部文件；
// 修改共享 schema 时必须同步本常量并更新 pluginSchemaV1SHA256（见 manifest_test.go）。
const pluginSchemaV1SHA256 = "34499784a45b9d921bc1da00f637a0db2b7f62767223cb37913ad82bea7aab85"

const pluginSchemaV1URL = "https://contracts.niceshoply.dev/manifests/plugin.schema.json"

const pluginSchemaV1 = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://contracts.niceshoply.dev/manifests/plugin.schema.json",
  "title": "NiceShoply Plugin Manifest v1",
  "description": "扩展 Manifest v1：runtime.type ∈ remote | sidecar | wasm（ADR-013）。禁止插件独立数据库 schema、禁止 in-process .so。",
  "type": "object",
  "additionalProperties": false,
  "required": [
    "schemaVersion",
    "id",
    "name",
    "description",
    "vendor",
    "version",
    "license",
    "compatibility",
    "runtime",
    "capabilities"
  ],
  "properties": {
    "schemaVersion": { "const": "1" },
    "id": {
      "type": "string",
      "pattern": "^[a-z0-9]+(\\.[a-z0-9-]+)+$",
      "maxLength": 128,
      "description": "反向域名风格小写唯一 ID，如 com.example.epay"
    },
    "name": { "type": "string", "minLength": 1, "maxLength": 100 },
    "description": { "type": "string", "minLength": 1, "maxLength": 1000 },
    "vendor": { "type": "string", "minLength": 1, "maxLength": 100 },
    "version": {
      "type": "string",
      "pattern": "^(0|[1-9]\\d*)\\.(0|[1-9]\\d*)\\.(0|[1-9]\\d*)(-[0-9A-Za-z.-]+)?(\\+[0-9A-Za-z.-]+)?$"
    },
    "license": { "type": "string", "minLength": 1, "maxLength": 200 },
    "compatibility": {
      "type": "object",
      "additionalProperties": false,
      "required": ["niceshoply", "pluginApi"],
      "properties": {
        "niceshoply": { "type": "string", "minLength": 1, "maxLength": 100 },
        "pluginApi": { "const": "1" }
      }
    },
    "runtime": {
      "oneOf": [
        {
          "title": "remote",
          "type": "object",
          "additionalProperties": false,
          "required": ["type", "entry"],
          "properties": {
            "type": { "const": "remote" },
            "entry": { "type": "string", "pattern": "^https://[^\\s]+$" },
            "timeoutMs": { "type": "integer", "minimum": 100, "maximum": 60000, "default": 5000 }
          }
        },
        {
          "title": "sidecar",
          "type": "object",
          "additionalProperties": false,
          "required": ["type", "entry"],
          "properties": {
            "type": { "const": "sidecar" },
            "entry": { "type": "string", "minLength": 1, "maxLength": 500 },
            "healthcheck": { "type": "string", "pattern": "^/[^\\s]*$" },
            "timeoutMs": { "type": "integer", "minimum": 100, "maximum": 60000, "default": 3000 },
            "resources": {
              "type": "object",
              "additionalProperties": false,
              "required": ["cpu", "memoryMb", "maxConcurrency"],
              "properties": {
                "cpu": { "type": "number", "minimum": 0.1, "maximum": 16 },
                "memoryMb": { "type": "integer", "minimum": 32, "maximum": 65536 },
                "maxConcurrency": { "type": "integer", "minimum": 1, "maximum": 100 }
              }
            },
            "network": {
              "type": "array",
              "uniqueItems": true,
              "items": {
                "type": "string",
                "pattern": "^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$"
              }
            }
          }
        },
        {
          "title": "wasm",
          "type": "object",
          "additionalProperties": false,
          "required": ["type", "entry"],
          "properties": {
            "type": { "const": "wasm" },
            "entry": {
              "type": "string",
              "pattern": "^[A-Za-z0-9_./-]+\\.wasm$",
              "not": { "pattern": "\\.\\.|^/" }
            },
            "timeoutMs": { "type": "integer", "minimum": 1, "maximum": 500, "default": 50 },
            "limits": {
              "type": "object",
              "additionalProperties": false,
              "required": ["memoryMb", "fuel"],
              "properties": {
                "memoryMb": { "type": "integer", "minimum": 1, "maximum": 1024 },
                "fuel": { "type": "integer", "minimum": 1000, "maximum": 100000000000 }
              }
            }
          }
        }
      ]
    },
    "capabilities": {
      "type": "array",
      "minItems": 1,
      "uniqueItems": true,
      "items": {
        "type": "string",
        "enum": [
          "catalog:read",
          "orders:read",
          "orders:notes.write",
          "inventory:read",
          "checkout:fee",
          "payment:provider",
          "shipping:provider",
          "notification:channel",
          "admin:slot",
          "network:connector",
          "webhooks:subscribe",
          "storage:kv",
          "storage:records",
          "storage:object",
          "theme:extension"
        ]
      }
    },
    "hooks": {
      "type": "array",
      "maxItems": 20,
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["name", "mode"],
        "properties": {
          "name": {
            "type": "string",
            "enum": ["checkout.fee", "discount.calculate", "shipping.rate", "cart.validate", "payment.filter"]
          },
          "mode": { "const": "sync" },
          "timeoutMs": { "type": "integer", "minimum": 1, "maximum": 2000, "default": 300 },
          "onFailure": { "type": "string", "enum": ["use_default", "reject"], "default": "use_default" }
        }
      }
    },
    "webhooks": {
      "type": "array",
      "maxItems": 50,
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["topic", "eventVersion", "path"],
        "properties": {
          "topic": { "type": "string", "pattern": "^[a-z]+(\\.[a-z_]+)+$" },
          "eventVersion": { "type": "string", "pattern": "^[1-9][0-9]*$" },
          "path": { "type": "string", "pattern": "^/[^\\s]*$", "maxLength": 500 }
        }
      }
    },
    "settingsSchema": {
      "type": "object",
      "description": "JSON Schema，用于后台动态配置与校验"
    },
    "adminUi": {
      "type": "array",
      "maxItems": 20,
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["slot", "entry"],
        "properties": {
          "slot": {
            "type": "string",
            "enum": ["order.details.card", "product.details.card", "orders.index.bulk", "settings.page"]
          },
          "entry": { "type": "string", "pattern": "^https://[^\\s]+$" }
        }
      }
    },
    "themeExtensions": {
      "type": "array",
      "maxItems": 20,
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["blockId", "name", "slots", "entry"],
        "properties": {
          "blockId": { "type": "string", "pattern": "^[a-z0-9-]+$", "maxLength": 64 },
          "name": { "type": "string", "minLength": 1, "maxLength": 100 },
          "slots": {
            "type": "array",
            "minItems": 1,
            "uniqueItems": true,
            "items": {
              "type": "string",
              "enum": [
                "product.detail.bottom",
                "product.detail.after_price",
                "cart.drawer.footer",
                "header.after",
                "footer.before"
              ]
            }
          },
          "entry": { "type": "string", "pattern": "^https://[^\\s]+$" },
          "settingsSchema": { "type": "object" }
        }
      }
    },
    "data": {
      "type": "object",
      "additionalProperties": false,
      "required": ["disposition"],
      "properties": {
        "kv": { "type": "boolean", "default": false },
        "objects": { "type": "boolean", "default": false },
        "disposition": { "type": "string", "enum": ["retain", "delete"] },
        "records": {
          "type": "array",
          "maxItems": 50,
          "items": {
            "type": "object",
            "additionalProperties": false,
            "required": ["collection", "schema"],
            "properties": {
              "collection": { "type": "string", "pattern": "^[a-z][a-z0-9_]{0,63}$" },
              "schema": { "type": "object" }
            }
          }
        }
      }
    },
    "oauth": {
      "type": "object",
      "additionalProperties": false,
      "required": ["authorizeUrl", "tokenUrl", "scopes"],
      "properties": {
        "authorizeUrl": { "type": "string", "pattern": "^https://[^\\s]+$" },
        "tokenUrl": { "type": "string", "pattern": "^https://[^\\s]+$" },
        "scopes": {
          "type": "array",
          "minItems": 1,
          "uniqueItems": true,
          "items": { "type": "string", "minLength": 1, "maxLength": 100 }
        }
      }
    },
    "signature": { "type": "string", "minLength": 1, "maxLength": 4000 },
    "checksum": { "type": "string", "pattern": "^sha256:[0-9a-f]{64}$" },
    "changelog": { "type": "string", "maxLength": 4000 }
  },
  "allOf": [
    {
      "if": {
        "properties": { "runtime": { "properties": { "type": { "const": "remote" } }, "required": ["type"] } },
        "required": ["runtime"]
      },
      "then": {
        "required": ["oauth"],
        "not": { "required": ["hooks"] }
      },
      "else": {
        "properties": {
          "oauth": false,
          "adminUi": false,
          "themeExtensions": false,
          "webhooks": false
        }
      }
    },
    {
      "if": {
        "properties": { "runtime": { "properties": { "type": { "const": "wasm" } }, "required": ["type"] } },
        "required": ["runtime"]
      },
      "then": {
        "properties": {
          "capabilities": {
            "items": {
              "enum": [
                "checkout:fee",
                "payment:provider",
                "shipping:provider",
                "catalog:read",
                "cart:validate"
              ]
            }
          }
        }
      }
    },
    {
      "if": {
        "properties": { "runtime": { "properties": { "type": { "const": "sidecar" } }, "required": ["type"] } },
        "required": ["runtime"]
      },
      "then": {
        "properties": {
          "hooks": {
            "items": {
              "properties": {
                "timeoutMs": { "type": "integer", "minimum": 1, "maximum": 2000 }
              }
            }
          }
        }
      }
    }
  ]
}
`
