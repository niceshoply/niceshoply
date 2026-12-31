'use client';
// spec: UC-ADMIN-005
import { formatDateTime } from '@/lib/format';
import {
  THEME_SLOTS,
  formatSettingsData,
  pointerBadge,
  shortChecksum,
  themeSlotBadgeClass,
  themeSlotLabel,
  type ThemePointers,
} from '@/lib/themes';

// 三槽位指针卡片（active / previous / preview）：主题列表页与详情页共用，只读展示。
export function ThemePointerCards({ pointers }: { pointers: ThemePointers | null }) {
  return (
    <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(240px, 1fr))', gap: 12 }}>
      {THEME_SLOTS.map((slot) => {
        const p = pointers ? pointers[slot] : null;
        return (
          <div key={slot} style={{ border: '1px solid var(--line)', borderRadius: 8, padding: 12 }}>
            <span className={themeSlotBadgeClass(slot)}>{themeSlotLabel(slot)}</span>
            {p ? (
              <>
                <p style={{ margin: '8px 0 4px' }}>
                  <strong><code>{pointerBadge(p)}</code></strong>
                </p>
                <div className="muted">
                  checksum：<code title={p.checksum}>{shortChecksum(p.checksum)}</code>
                </div>
                <div className="muted">更新时间：{formatDateTime(p.updated_at)}</div>
                <div className="muted">操作者：{p.updated_by ?? '—'}</div>
                <details style={{ marginTop: 6 }}>
                  <summary className="muted" style={{ cursor: 'pointer' }}>settings_data 配置快照</summary>
                  <pre
                    style={{
                      margin: '6px 0 0',
                      padding: 8,
                      background: '#f1f5f9',
                      borderRadius: 6,
                      overflow: 'auto',
                      fontSize: 12,
                    }}
                  >
                    {formatSettingsData(p.settings_data)}
                  </pre>
                </details>
              </>
            ) : (
              <p className="muted" style={{ margin: '8px 0 0' }}>未设置</p>
            )}
          </div>
        );
      })}
    </div>
  );
}
