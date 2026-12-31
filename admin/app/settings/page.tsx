// spec: UC-EXT-017
import { ExtensionSlotHost } from '@/components/ExtensionSlotHost';

export default function AdminSettingsPage() {
  return (
    <div>
      <h1>设置</h1>
      <div className="card">
        <h3>常规</h3>
        <p className="muted">管理后台常规设置与扩展配置入口。</p>
      </div>
      <ExtensionSlotHost slot="settings.page" resourceId="general" title="扩展设置" />
    </div>
  );
}
