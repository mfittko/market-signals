'use client';
import { GoBotsCard } from '@/components/GoBots';
import { BotsRow } from '@/components/MainNav';
import { SettingsFrame } from '@/components/SettingsTabs';

export default function BotsPage() {
  return <SettingsFrame title="Bots" row={<BotsRow />}>{({ s, busy, reload, epoch }) => <GoBotsCard bots={s.bot?.bots ?? {}} loading={busy} reload={reload} epoch={epoch} />}</SettingsFrame>;
}
