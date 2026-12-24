import {
  ScanSearch, ChartNoAxesColumn, Zap, Video, Container,
  ServerCog,
  Truck,
  Gauge,
  Cog,
  ScrollText,
  Cloud,
  Globe,
  ShieldCheck,
  Network,
  Database,
  FolderOpen,
  ChartPie,
  Clock,
  Archive,
  Trash2,
  BrickWall,
  Mail,
  MailCheck,
  Users,
  UserCog,
  Code,
  CircleArrowUp,
  HardDriveUpload,
  Package,
  Blocks,
  ShieldAlert,
  Shield,
  Paintbrush,
  Wallet,
  CreditCard,
  Rocket,
  Puzzle,
  BellRing,
  Map as MapIcon,
  Activity,
  LifeBuoy,
} from '@lucide/svelte';
import { modulePage, isLocal } from './siteModules.js';
import { t, i18n } from './i18n.svelte.js';
import { session } from './session.svelte.js';

// stage: the roadmap stage that delivers a section still under construction.
export const navGroups = [
  {
    key: 'overview',
    items: [
      { path: '/', key: 'dashboard', icon: Gauge },
      { path: '/activity', key: 'activity', icon: ScrollText },
      { path: '/notices', key: 'notices', icon: BellRing },
      { path: '/map', key: 'map', icon: MapIcon },
      { path: '/support', key: 'support', icon: LifeBuoy, admin: true },
    ],
  },
  {
    key: 'hosting',
    items: [
      { path: '/sites', key: 'sites', icon: Globe },
      { path: '/analytics', key: 'analytics', icon: ChartNoAxesColumn, module: true },
      { path: '/siteaudit', key: 'siteaudit', icon: ScanSearch, module: true },
      { path: '/speed', key: 'speed', icon: Zap, module: true },
      { path: '/shield', key: 'shield', icon: Shield, module: true },
      { path: '/replay', key: 'replay', icon: Video, module: true },
      { path: '/dns', key: 'dns', icon: Network },
      { path: '/cloudflare', key: 'cloudflare', icon: Cloud, module: true },
      { path: '/ssl', key: 'ssl', icon: ShieldCheck },
      { path: '/databases', key: 'databases', icon: Database },
      { path: '/mail', key: 'mail', icon: Mail },
      { path: '/antispam', key: 'antispam', icon: MailCheck, module: true },
      { path: '/cron', key: 'cron', icon: Clock },
    ],
  },
  {
    key: 'access',
    items: [
      { path: '/files', key: 'files', icon: FolderOpen },
      { path: '/diskanalyzer', key: 'diskanalyzer', icon: ChartPie, module: true },
      { path: '/ftp', key: 'ftp', icon: HardDriveUpload },
    ],
  },
  {
    key: 'security',
    items: [
      { path: '/backups', key: 'backups', icon: Archive },
      { path: '/trash', key: 'trash', icon: Trash2 },
      { path: '/watch', key: 'watch', icon: ShieldAlert },
      { path: '/firewall', key: 'firewall', icon: BrickWall, admin: true },
    ],
  },
  {
    key: 'server',
    items: [
      { path: '/cluster', key: 'cluster', icon: ServerCog, module: true, admin: true },
      { path: '/services', key: 'services', icon: Cog, admin: true },
      { path: '/docker', key: 'docker', icon: Container, module: true },
      { path: '/php', key: 'php', icon: Code, admin: true },
      { path: '/addons', key: 'addons', icon: Blocks, admin: true },
      { path: '/modules', key: 'modules', icon: Puzzle, admin: true },
      { path: '/update', key: 'update', icon: CircleArrowUp, admin: true },
    ],
  },
  {
    key: 'clients',
    items: [
      { path: '/users', key: 'users', icon: Users, admin: true },
      { path: '/plans', key: 'plans', icon: Package, admin: true },
      { path: '/billingpro', key: 'billingpro', icon: Wallet, module: true },
      { path: '/billing', key: 'billing', icon: Wallet, admin: true },
      { path: '/payment', key: 'payment', icon: CreditCard, client: true },
    ],
  },
  {
    key: 'tools',
    items: [
      { path: '/migrate', key: 'migrate', icon: Truck, admin: true },
      { path: '/branding', key: 'branding', icon: Paintbrush, admin: true },
    ],
  },
  {
    key: 'account',
    items: [
      { path: '/profile', key: 'profile', icon: UserCog },
      { path: '/setup', key: 'setup', icon: Rocket, hidden: true },
    ],
  },
];

export const allItems = navGroups.flatMap((g) => g.items);

// The menu with the pages of local modules, which name themselves.
const localItems = () =>
  (session.modules || []).filter((m) => isLocal(m.name)).map((m) => ({ path: '/' + m.name, key: m.name, icon: Puzzle, module: true, title: m.title || {} }));
// The disk analyzer grew into tools for the whole server (0.2.0). For an
// administrator the page stands with the server; clients have only the disk
// part. The key stays: favourites and licences know the module by it.
const serverTools = () => session.user?.role === 'admin' && !!session.modules?.some((m) => m.name === 'diskanalyzer' && !/^0\.[01]\./.test(m.version || '0.1.'));
function grown(g) {
  if (g.key === 'access') return { ...g, items: g.items.filter((i) => i.key !== 'diskanalyzer') };
  if (g.key !== 'server') return g;
  const page = allItems.find((i) => i.key === 'diskanalyzer');
  const at = g.items.findIndex((i) => i.key === 'services') + 1;
  return { ...g, items: [...g.items.slice(0, at), { ...page, icon: Activity, text: 'servertools' }, ...g.items.slice(at)] };
}
export const menu = () => navGroups.map((g) => (g.key === 'overview' ? { ...g, items: [...g.items, ...localItems()] } : serverTools() ? grown(g) : g));
export const menuItems = () => menu().flatMap((g) => g.items);
export const itemName = (i) => (i.title ? i.title[i18n.lang] || i.title.uk || i.title.en || i.key : t('nav.' + (i.text || i.key)));
export const itemHint = (i) => t(i.title ? 'modules.local' : 'map.' + (i.text || i.key));

// What a guest of somebody's site sees, see share.go.
const guestPages = { sites: () => true, activity: () => true, profile: () => true, files: () => session.guestCan.files, databases: () => session.guestCan.databases };

export function visible(item, user) {
  if (user?.guest) return !!guestPages[item.key]?.();
  // The client's payment page shows only once the administrator turned billing on.
  if (item.admin && user?.role !== 'admin') return false;
  if (item.module) return !!session.modules?.some(m => m.name === item.key && modulePage(m));
  if (user?.role === 'reseller') {
    if (item.key === 'users') return !!session.modules?.some(m => m.name === 'billingpro');
    // A reseller pays the server's owner only when the reseller plan has a price.
    if (item.key === 'payment') return session.billing && session.pays;
  }
  if (item.client) return user?.role !== 'admin' && session.billing;
  return !item.admin || user?.role === 'admin';
}
