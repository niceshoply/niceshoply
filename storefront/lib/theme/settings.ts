// 主题全局 settings：schema 默认值 + settings_data 合并与校验（规范 §4/§9.7）。
import type { SettingsData, SettingsSchema } from './types';
import { checkSettingValue, schemaFieldToValue } from './values';

export function defaultSettings(schema: SettingsSchema): SettingsData {
  const out: SettingsData = {};
  for (const [key, field] of Object.entries(schema?.properties ?? {})) {
    if (field.default !== undefined) out[key] = field.default;
    else if (field.type === 'boolean') out[key] = false;
    else if (field.type === 'number' || field.type === 'range') out[key] = field.min ?? 0;
    else out[key] = '';
  }
  return out;
}

export interface ResolvedSettings {
  values: SettingsData;
  errors: string[];
}

/**
 * 合并顺序：schema 默认值 <- settings_data 显式值。
 * settings_data 出现 schema 未声明的 key、或值不合法时记录错误（调用方决定拒绝或回退）。
 */
export function resolveSettings(schema: SettingsSchema, data: SettingsData | undefined): ResolvedSettings {
  const values = defaultSettings(schema);
  const errors: string[] = [];
  const input = data ?? {};

  for (const key of Object.keys(input)) {
    if (!Object.prototype.hasOwnProperty.call(schema?.properties ?? {}, key)) {
      errors.push(`config/settings_data.json: 未知设置项 "${key}"（settings_schema 未声明）`);
    }
  }

  for (const [key, field] of Object.entries(schema?.properties ?? {})) {
    if (!Object.prototype.hasOwnProperty.call(input, key)) continue;
    const v = input[key];
    const fieldErrors = checkSettingValue(
      `config/settings_data.json:${key}`,
      v,
      schemaFieldToValue(field),
    );
    if (fieldErrors.length) {
      errors.push(...fieldErrors);
    } else {
      values[key] = v;
    }
  }

  return { values, errors };
}
