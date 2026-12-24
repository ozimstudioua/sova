// What the quick search knows besides the server's list: the settings inside
// pages. A new block or setting in the panel gets a line here.
//
// [title, href, words, options]: title is the text key shown both here and on
// the page, where it is found and highlighted after the jump (lib/jump.js);
// words are other names people look for it by, in both languages.
// options: at: other text keys to look for on the page; tab: a tab to press
// first; client: for clients only; all: for everyone (the rest: administrators).

export const pageWords = {
  support: 'підтримка допомога написати розробнику баг помилка звернення тікет скарга пропозиція ідея support help ticket bug report feedback contact',
  dashboard: 'головна огляд навантаження процесор памʼять диск cpu ram uptime ip графік load disk overview home',
  activity: 'журнал лог аудит історія хто що робив дії audit log history',
  sites: 'сайт домен створити сайт wordpress website domain vhost nginx apache',
  dns: 'днс домен записи неймсервер зона ns a mx txt cname soa nameserver',
  ssl: 'сертифікат https lets encrypt letsencrypt замок tls certificate',
  databases: 'бд база mysql mariadb postgresql phpmyadmin sql database DB Doctor повільні запити діагностика індекси',
  antispam: 'antispam spam rspamd антиспам спам фільтр листів чорний список білий список фішинг віруси вкладення clamav розсилка ліміт листів',
  shield: 'shield waf firewall attacks захист сайтів атаки злам sql xss хакери боти перебір паролів вразливості',
  siteaudit: 'site audit seo inspector 404 robots sitemap перевірка аудит сайтів помилки посилань скриншот javascript',
  mail: 'мейл імейл email пошта скринька smtp imap pop3 postfix dovecot roundcube вебпошта',
  cloudflare: 'cloudflare DNS proxy SSL TLS WAF захист кеш cache under attack development mode',
  replay: 'replay session recording clarity запис візитів сесій дій відтворення поведінка відвідувачів чому не реєструються аналіз ШІ',
  diskanalyzer: 'історія навантаження хто вантажив сервер вночі load history top htop процеси процес вбити завершити kill process навантаження cpu памʼять ram server tools інструменти сервера ncdu du disk space size місце на диску розмір великі файли теки аналіз диска',
  files: 'файловий менеджер тека папка завантажити sftp права file manager upload folder chmod',
  ftp: 'фтп ftp ftps filezilla акаунт pure-ftpd proftpd vsftpd',
  cron: 'крон cron планувальник розклад завдання за часом schedule task job',
  backups: 'бекап бекапи копії backup backups dropbox дропбокс google drive гугл диск хмара сховище s3 sftp',
  trash: 'кошик корзина смітник видалене відновити видалений сайт базу користувача файл повернути trash recycle bin deleted restore undelete',
  watch: 'вірус віруси зараження шкідливий код антивірус нові файли malware virus infected scan',
  firewall: 'фаєрвол файрвол брандмауер порт порти ip блокування бан iptables nftables ufw fail2ban port ban block',
  services: 'служби сервіс перезапустити рестарт nginx mysql systemd restart service',
  php: 'пхп php версія розширення extension ioncube version fpm',
  addons: 'програми пакети встановити redis node composer install packages',
  modules: 'модуль sova ai аналітика прискорення wordpress pro купити ліцензія module license',
  docker: 'докер контейнер контейнери compose nextcloud n8n gitea grafana vaultwarden uptime kuma застосунок container image volume app',
  update: 'оновити версія панель апдейт upgrade update version',
  users: 'користувач клієнт акаунт логін пароль адміністратор роль user client account role',
  plans: 'тариф план ліміт квота ресурси plan quota limit tariff',
  billing: 'білінг оплата рахунок гроші валюта invoice payment billing currency',
  payment: 'оплата рахунок тариф invoice payment',
  migrate: 'міграція перенести переїзд з іншого сервера імпорт import transfer move server',
  branding: 'логотип назва панелі колір бренд white label logo brand color',
  notices: 'сповіщення повідомлення telegram телеграм листи notifications alerts',
  map: 'де знайти налаштування карта меню допомога усі налаштування where find settings help',
  profile: 'профіль мій акаунт налаштування settings account',
  setup: 'майстер тур перші кроки wizard tour start',
};

const admin = [
  ['sup.new', '/support', 'написати в підтримку sova тікет баг репорт повідомити про помилку звʼязок зворотний зв’язок ticket bug report feedback contact developer'],
  // ---- firewall
  ['ssh.title', '/firewall', 'ssh порт 22 змінити порт ssh port change ссш sshd вхід на сервер'],
  ['fw.policy', '/firewall', 'політика блокувати все policy default drop accept', { at: ['fw.on', 'fw.off'] }],
  ['fw.rules', '/firewall', 'відкрити порт закрити порт правила файрвола дозволити ip open port allow rule'],
  ['fw.block_label', '/firewall', 'заблокувати ip бан адреси чорний список block ban blacklist', { at: ['fw.block'] }],
  ['fw.flood', '/firewall', 'забагато запитів обмеження частоти rate limit flood ddos боти напливу 429'],
  ['fw.f2b', '/firewall', 'fail2ban фейлтубан бан brute force брутфорс розблокувати unban jail підбір ssh'],
  // ---- server
  ['svc.reboot', '/services', 'перезавантаження сервер рестарт reboot restart server'],
  ['sys.title', '/services', 'імʼя сервера hostname хостнейм сервер server name'],
  ['sys.zone', '/services', 'часовий пояс час годинник дата timezone time clock', { at: ['sys.title'] }],
  ['sys.hostname', '/services', 'hostname хостнейм назва сервера server name', { at: ['sys.title'] }],
  ['sys.ntp', '/services', 'час синхронізація ntp time sync clock', { at: ['sys.title'] }],
  ['swap.title', '/services', 'своп swap підкачка памʼять memory ram'],
  ['os.title', '/update', 'оновлення ubuntu debian apt пакети безпека system packages security updates'],
  ['os.auto', '/update', 'автооновлення безпеки unattended upgrades automatic security', { at: ['os.title'] }],
  ['upd.auto', '/update', 'автооновлення панелі sova оновити панель automatic update'],
  ['modules.auto', '/modules', 'автооновлення модулів оновити модулі module updates automatic'],
  ['php.repo_title', '/php', 'sury інша версія php 7.4 8.4 8.5 repository репозиторій'],
  ['php.ext', '/php', 'розширення php ioncube imagick redis gd intl extension module'],
  // ---- databases
  ['db.servers', '/databases', 'встановити mysql mariadb postgresql phpmyadmin пхпмайадмін database server install'],
  // ---- mail
  ['mail.settings', '/mail', 'поштовий сервер налаштування розмір листа сертифікат mail server settings', { at: ['mail.off_title'] }],
  ['mail.relay_on', '/mail', 'relay релей smtp sendpulse сендпульс smtp2go mailgun sendgrid gmail відправка листів', { at: ['mail.relay_change', 'mail.relay_setup', 'mail.settings', 'mail.out.title'] }],
  ['mail.queue', '/mail', 'черга листів не доходять листи застрягли queue postfix stuck', { at: ['mail.off_title'] }],
  ['mail.ptr', '/mail', 'ptr rdns зворотний запис reverse dns спам', { at: ['mail.off_title'] }],
  // ---- dns
  ['dns.settings', '/dns', 'ns1 ns2 неймсервери вторинний dns сервер nameserver secondary axfr bind', { at: ['dns.off_title'] }],
  ['dns.nameservers', '/dns', 'ns1 ns2 неймсервери nameserver', { at: ['dns.settings', 'dns.off_title'] }],
  // ---- sites
  ['mon.title', '/sites', 'моніторинг сайт не відповідає впав доступність uptime monitor down'],
  ['sites.tab.owners', '/sites', 'власник linux користувач системний користувач owner system user', { tab: 'sites.tab.owners' }],
  ['sites.tab.dns', '/sites', 'де міняти dns ns name сервери реєстратор ip перенесення сайтів nameservers registrar', { tab: 'sites.tab.dns' }],
  // ---- backups
  ['bk.plans', '/backups', 'розклад копій план автоматичні копії schedule backup plan'],
  ['bk.space.title', '/backups', 'скільки місця займають копії вільно диск графік backup size free space disk usage'],
  ['bk.storages', '/backups', 'сховище s3 sftp ftp amazon b2 хмара куди зберігати storage remote'],
  ['bk.apps.button', '/backups?setup=cloud', 'google drive dropbox гугл диск дропбокс хмара cloud'],
  ['bk.clients.title', '/backups', 'клієнти власні копії client backups'],
  ['bk.src.title', '/backups', 'копії з іншого сервера джерело remote source server'],
  ['bk.key.title', '/backups', 'ключ для сервера копій забирати копії звідси backup key server pull'],
  // ---- trash
  ['trash.keep', '/trash', 'скільки зберігати видалене кошик корзина час trash retention days'],
  // ---- new files
  ['watch.exclusions', '/watch', 'виключення налаштування нових файлів не перевіряти теку ігнорувати exclude ignore'],
  ['watch.owners', '/watch', 'вимкнути стеження за файлами watch owners off'],
  // ---- clients
  ['users.create', '/users', 'новий клієнт додати адміністратора new user client'],
  ['plans.create', '/plans', 'новий тариф new plan'],
  ['plans.quota_title', '/plans', 'квота диска обмеження місця disk quota'],
  ['paym.title', '/billing', 'приватбанк монобанк liqpay wayforpay stripe paypal картка еквайринг платіжна система реквізити card payment gateway', { at: ['bill.enable'] }],
  ['bill.currency', '/billing', 'валюта гривня долар євро currency uah usd eur'],
  ['bill.remind_days', '/billing', 'нагадування про оплату reminder'],
  ['bill.suspend_after', '/billing', 'вимикати за несплату борг прострочено suspend overdue'],
  ['bill.orders_on', '/billing', 'замовлення з сайту сайт білінгу order portal'],
  ['bill.invoices', '/billing', 'рахунки invoice', { at: ['bill.enable'] }],
  ['bill.panel_url', '/billing', 'адреса панелі url посилання для клієнтів panel address'],
  // ---- look and letters
  ['brand.name', '/branding', 'назва панелі white label panel name'],
  ['brand.logo', '/branding', 'логотип logo'],
  ['brand.color_on', '/branding', 'колір color'],
  ['brand.code.title', '/branding', 'прибрати працює на sova код підтримки support code remove powered'],
  ['brand.letters', '/branding', 'вигляд листів шаблон листа email template letter'],
  // ---- migration
  ['mig.old_title', '/migrate', 'ключ перенесення transfer key'],
  ['mig.new_title', '/migrate', 'cpanel directadmin ispmanager plesk hestia перенести сайти імпорт import from another panel'],
  // ---- profile, administrators only
  ['tok.title', '/profile', 'api токен ключ апі token key whmcs інтеграція'],
];

const everyone = [
  [{ label: 'Telegram', key: 'telegram' }, '/notices', 'телеграм тг бот сповіщення повідомлення chat bot notifications токен бота botfather', { all: true }],
  ['mailn.title', '/notices', 'сповіщення на email листи notifications mail alerts', { all: true }],
  ['ntc.title', '/notices', 'сповіщення повідомлення вимкнути сповіщення які нові файли сайт сервер копії notifications alerts mute', { all: true }],
  ['menu.title', '/profile', 'меню налаштувати меню сховати приховати пункти порядок блоків обране зірочка favourites hide menu items reorder sidebar customise', { all: true }],
  ['profile.password', '/profile', 'змінити пароль входу в панель пароль панелі change password', { all: true }],
  ['profile.2fa', '/profile', '2fa двофакторка двоетапна otp google authenticator код two factor', { all: true }],
  ['profile.sessions', '/profile', 'сесії пристрої вийти всюди хто увійшов довірений пристрій не питати код sessions trusted devices logout', { all: true }],
  ['lang.label', '/profile', 'мова українська англійська language english ukrainian', { all: true, at: ['profile.appearance'] }],
  ['theme.label', '/profile', 'темна тема світла тема оформлення dark light mode theme', { all: true, at: ['profile.appearance'] }],
  ['lock.setting', '/profile', 'блокування екрана телефон випадкові дотики розблокувати провести пальцем screen lock phone accidental touch slide unlock', { all: true, at: ['profile.appearance'] }],
  ['sites.create', '/sites', 'новий сайт додати домен add new site domain', { all: true }],
  ['db.create', '/databases', 'нова база додати базу new database', { all: true }],
  ['virus.title', '/watch', 'антивірус вірус шкідливий код clamav перевірити сайт virus malware scan antivirus', { all: true }],
  ['dbr.title', '/databases', 'віддалений доступ до бази з іншого компʼютера сервера heidisql dbeaver workbench ip remote mysql 3306 5432', { all: true }],
  ['db.export', '/databases', 'експорт sql дамп бази завантажити базу скачати export sql dump download database', { all: true }],
  ['dbi.open', '/databases', 'імпорт sql дамп бази залити базу завантажити дамп import sql dump mysqldump pg_dump restore database', { all: true }],
  ['dns.create', '/dns', 'нова зона додати домен new zone', { all: true, at: ['dns.off_title'] }],
  ['mail.add_domain', '/mail', 'нова пошта додати домен скринька new mail domain mailbox', { all: true, at: ['mail.off_title'] }],
  ['mail.access', '/mail', 'outlook thunderbird імап imap smtp pop3 порти пошти 993 465 587 налаштувати пошту на телефоні вебпошта webmail', { all: true, at: ['mail.off_title'] }],
  ['files.access_title', '/files', 'sftp ssh ключі ключ доступ до файлів filezilla winscp пароль власника keys access', { all: true }],
  ['ftp.create', '/ftp', 'новий фтп new ftp account', { all: true, at: ['ftp.off_title'] }],
  ['cron.create', '/cron', 'новий крон new cron job', { all: true }],
  ['bk.copies', '/backups', 'відновити з копії завантажити копію restore download backup', { all: true }],
  ['bk.c.plans', '/backups', 'мій розклад копій schedule', { client: true }],
  ['bk.c.places', '/backups', 'google drive dropbox s3 сховище storage', { client: true }],
  ['pay.how', '/payment', 'як оплатити реквізити картка pay card', { client: true, billing: true }],
  ['pay.plans', '/payment', 'змінити тариф change plan', { client: true, billing: true }],
];

// Settings of one site: [title, tab, words, options].
export const siteSettings = [
  ['cms.title', 'overview', 'wordpress вордпрес joomla drupal opencart встановити cms install'],
  ['site.paths', 'overview', 'шлях тека файли сайту де лежить path folder'],
  ['ssl.force', 'ssl', 'редирект на https перенаправлення http redirect', { at: ['ssl.on', 'ssl.off'] }],
  ['ssl.get_le', 'ssl', 'https сертифікат випустити lets encrypt certificate issue', { at: ['ssl.reissue', 'ssl.off', 'ssl.on'] }],
  ['ssl.upload', 'ssl', 'власний сертифікат ключ pem own certificate'],
  ['ssl.hsts', 'ssl', 'hsts', { at: ['ssl.on', 'ssl.off'] }],
  ['site.php_version', 'settings', 'версія php змінити php version 7.4 8.3 8.4'],
  ['site.php.memory', 'php', 'memory_limit memory limit памʼять php'],
  ['site.php.upload', 'php', 'upload_max_filesize post_max_size розмір файлу завантаження upload size'],
  ['site.php.exec', 'php', 'max_execution_time таймаут timeout 504'],
  ['site.php.children', 'php', 'max_children процеси fpm workers'],
  ['site.php.errors', 'php', 'display_errors показати помилки php errors debug'],
  ['site.php.charset', 'php', 'default_charset кодування windows-1251 cp1251 koi8 кракозябри незрозумілі символи encoding charset'],
  ['php.x.more', 'php', 'php.ini директиви розширені налаштування mysql_ ereg старий код ini directives'],
  ['git.settings', 'git', 'github gitlab репозиторій деплой розгортання вебхук deploy repository webhook'],
  ['stg.title', 'staging', 'тестова копія стейджинг клон сайту staging clone test copy'],
  ['traffic.title', 'traffic', 'трафік скільки гігабайтів віддав сайт bandwidth traffic usage'],
  ['site.tab.share', 'share', 'доступ запросити розробник менеджер поділитися спільний гість invite developer share access guest', { at: ['share.title'] }],
  ['site.tab.logs', 'logs', 'логи помилки access error log журнал сайту 500 502', { at: ['site.log.filter'] }],
  ['site.mode', 'settings', 'режим apache nginx htaccess проксі node перенаправлення proxy mode redirect'],
  ['site.aliases', 'settings', 'додатковий домен аліас синонім alias domain'],
  ['site.www', 'settings', 'www без www'],
  ['site.doc_root', 'settings', 'коренева тека public document root docroot public_html'],
  ['site.max_body', 'settings', 'client_max_body_size 413 великий файл request too large'],
  ['auth.title', 'settings', 'закрити сайт паролем htpasswd basic auth password protect'],
];

const addons = ['git', 'composer', 'nodejs', 'node20', 'node22', 'node24', 'redis', 'memcached', 'imagemagick', 'ffmpeg', 'jpegoptim', 'optipng', 'pngquant', 'webp', 'clamav', 'supervisor', 'python', 'zip', 'rsync', 'mc', 'htop', 'ncdu'];
const addonWords = { clamav: 'антивірус virus', redis: 'кеш cache', memcached: 'кеш cache', nodejs: 'node npm', node20: 'node npm', node22: 'node npm', node24: 'node npm', mc: 'mc' };

// goal is where on its page the setting with this key is, for lib/jump.js.
export function goal(t, key) {
  const row = [...everyone, ...admin, ...siteSettings].find(([title]) => (title.key || title) === key);
  if (!row) return null;
  const [title, , , o = {}] = row;
  return { at: [title.label || t(title), ...(o.at || []).map((k) => t(k))], tab: o.tab && t(o.tab) };
}

// The settings a user can open. t is the translator, user and billing come
// with the session; sites is how the index names the user's sites.
export function settings(t, user, billing, sites) {
  const isAdmin = user?.role === 'admin';
  const page = (href) => t('nav.' + (href.split(/[/?]/)[1] || 'dashboard'));
  const item = ([title, href, words, o = {}]) => {
    const label = typeof title === 'string' ? t(title) : title.label;
    return { type: 'setting', key: title.key || title, label, sub: page(href), href, keys: words, jump: { at: [label, ...(o.at || []).map((k) => t(k))], tab: o.tab && t(o.tab) } };
  };
  const out = everyone.filter(([, , , o]) => o.all || (!isAdmin && o.client && (!o.billing || (billing && user?.role !== 'reseller')))).map(item);
  if (isAdmin) {
    out.push(...admin.map(item));
    out.push(...addons.map((k) => item(['addon.' + k, '/addons', addonWords[k] || ''])));
  }
  // Without a site's name these lead to the only site, or to the list.
  const one = sites.length === 1 ? sites[0] : null;
  for (const [title, tab, words, o = {}] of siteSettings) {
    const label = t(title);
    const at = [label, ...(o.at || []).map((k) => t(k))];
    const where = t('site.tab.' + tab);
    const base = { type: 'setting', label, keys: words, sub: t('nav.sites') + ' › ' + (one ? one.label : t('palette.a_site')) + ' › ' + where };
    out.push(one ? { ...base, href: one.href + '?tab=' + tab, jump: { at } } : { ...base, href: '/sites', boost: -2 });
    if (one) continue;
    for (const s of sites) out.push({ type: 'setting', label, sub: s.label + ' › ' + where, owner: s.label, ownerKeys: s.keys, href: s.href + '?tab=' + tab, keys: words, boost: 10, jump: { at } });
  }
  return out;
}
