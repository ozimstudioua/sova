import {
  Truck,
  Gauge,
  Cog,
  ScrollText,
  Globe,
  ShieldCheck,
  Network,
  Database,
  FolderOpen,
  Clock,
  Archive,
  BrickWall,
  Mail,
  Users,
  UserCog,
  Code,
  CircleArrowUp,
  HardDriveUpload,
  Package,
  Blocks,
  ShieldAlert,
  Paintbrush,
  Wallet,
  CreditCard,
  Rocket,
} from '@lucide/svelte';
import { session } from './session.svelte.js';

// stage: the roadmap stage that delivers a section still under construction.
export const navGroups = [
  {
    key: 'server',
    items: [
      { path: '/', key: 'dashboard', icon: Gauge },
      { path: '/services', key: 'services', icon: Cog, admin: true },
      { path: '/php', key: 'php', icon: Code, admin: true },
      { path: '/addons', key: 'addons', icon: Blocks, admin: true },
      { path: '/activity', key: 'activity', icon: ScrollText },
      { path: '/update', key: 'update', icon: CircleArrowUp, admin: true },
      // The first-run tour: reached from its own button, not the menu.
      { path: '/setup', key: 'setup', icon: Rocket, hidden: true },
    ],
  },
  {
    key: 'hosting',
    items: [
      { path: '/sites', key: 'sites', icon: Globe },
      { path: '/ssl', key: 'ssl', icon: ShieldCheck },
      { path: '/dns', key: 'dns', icon: Network },
      { path: '/databases', key: 'databases', icon: Database },
      { path: '/files', key: 'files', icon: FolderOpen },
      { path: '/watch', key: 'watch', icon: ShieldAlert },
      { path: '/ftp', key: 'ftp', icon: HardDriveUpload },
      { path: '/cron', key: 'cron', icon: Clock },
      { path: '/backups', key: 'backups', icon: Archive },
      { path: '/firewall', key: 'firewall', icon: BrickWall, admin: true },
      { path: '/migrate', key: 'migrate', icon: Truck, admin: true },
      { path: '/mail', key: 'mail', icon: Mail },
    ],
  },
  {
    key: 'access',
    items: [
      { path: '/users', key: 'users', icon: Users, admin: true },
      { path: '/plans', key: 'plans', icon: Package, admin: true },
      { path: '/billing', key: 'billing', icon: Wallet, admin: true },
      { path: '/payment', key: 'payment', icon: CreditCard, client: true },
      { path: '/branding', key: 'branding', icon: Paintbrush, admin: true },
      { path: '/profile', key: 'profile', icon: UserCog },
    ],
  },
];

export const allItems = navGroups.flatMap((g) => g.items);

export function visible(item, user) {
  // The client's payment page shows only once the administrator turned billing on.
  if (item.client) return user?.role !== 'admin' && session.billing;
  return !item.admin || user?.role === 'admin';
}
