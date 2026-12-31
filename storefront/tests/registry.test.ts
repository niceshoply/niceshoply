// spec: UC-THEME-006
import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import path from 'node:path';
import vendored from '@/lib/theme/registry.v1.json';
import { componentRegistry, REGISTRY_COMPONENT_TYPES } from '@/lib/theme/registry';

function findSharedRegistry(): string | null {
  let dir = __dirname;
  for (let i = 0; i < 7; i += 1) {
    const candidate = path.join(
      dir,
      'niceshoply-shared',
      'contracts',
      'manifests',
      'component-registry.v1.json',
    );
    if (fs.existsSync(candidate)) return candidate;
    const parent = path.dirname(dir);
    if (parent === dir) break;
    dir = parent;
  }
  return null;
}

describe('theme component registry v1', () => {
  it('implements every one of the 32 registry v1 component types', () => {
    const types = Object.keys((vendored as { components: Record<string, unknown> }).components);
    expect(types).toHaveLength(32);
    expect(REGISTRY_COMPONENT_TYPES).toHaveLength(32);
    for (const type of types) {
      const entry = componentRegistry[type];
      expect(entry, `missing registry entry for ${type}`).toBeTruthy();
      expect(typeof entry.component, `missing React implementation for ${type}`).toBe('function');
      expect(entry.type).toBe(type);
    }
  });

  it('exposes blockOnly flags and allowed block lists from the contract', () => {
    expect(componentRegistry['product-price'].blockOnly).toBe(true);
    expect(componentRegistry['product-detail'].blocks).toEqual([
      'product-price',
      'product-variant-picker',
      'product-buy-button',
      'product-description',
      'product-attributes',
      'product-share',
    ]);
  });

  const sharedPath = findSharedRegistry();
  // 独立 checkout（无 niceshoply-shared 仓库）时自动跳过；完整工作区中执行深比较。
  it.runIf(sharedPath)('vendored registry JSON matches shared contract when present', () => {
    const shared = JSON.parse(fs.readFileSync(sharedPath as string, 'utf8'));
    expect(vendored).toEqual(shared);
  });
});
