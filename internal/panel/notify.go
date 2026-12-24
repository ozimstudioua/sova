package panel

import (
	"context"
	"fmt"
	"html"
	"strings"
	"time"

	"sova/internal/buildinfo"
	"sova/internal/sysinfo"
	"sova/internal/update"
)

// Notifications go to the Telegram chats users linked to their accounts.
// Each has a category a user can mute.

var noticeCats = []string{"security", "sites", "files", "deploy", "server", "backups", "ssl", "updates", "billing"}

type notice struct {
	Cat      string
	Users    []int64 // these users
	Admins   bool    // and every administrator
	Silent   bool    // no sound: good news
	Text     func(lang string) string
	Keyboard func(lang string) *tgKeyboard
	NoMail   bool // sent by mail some other way already
}

// notify sends n to its recipients' linked chats, in each one's language.
func (s *Server) notify(n notice) {
	ids := s.recipients(n)
	go s.mailNotice(n, ids)
	if s.tg == nil || !s.tg.ready() {
		return
	}
	type dest struct {
		chat  int64
		lang  string
		muted string
	}
	var list []dest
	for id := range ids {
		var d dest
		if s.db.QueryRow(`SELECT t.chat_id, u.lang, t.muted FROM telegram_links t JOIN users u ON u.id = t.user_id
			WHERE t.user_id = ? AND u.status = 'active'`, id).Scan(&d.chat, &d.lang, &d.muted) == nil {
			list = append(list, d)
		}
	}
	for _, d := range list {
		if muted(d.muted, n.Cat) {
			continue
		}
		var kb *tgKeyboard
		if n.Keyboard != nil {
			kb = n.Keyboard(d.lang)
		}
		s.tg.notice(d.chat, n.Text(d.lang), kb, n.Silent)
	}
}

func (s *Server) recipients(n notice) map[int64]bool {
	ids := map[int64]bool{}
	for _, id := range n.Users {
		ids[id] = true
	}
	if n.Admins {
		rows, err := s.db.Query(`SELECT id FROM users WHERE role = 'admin' AND status = 'active'`)
		if err == nil {
			for rows.Next() {
				var id int64
				if rows.Scan(&id) == nil {
					ids[id] = true
				}
			}
			rows.Close()
		}
	}
	return ids
}

func muted(list, cat string) bool {
	for _, c := range strings.Split(list, ",") {
		if c == cat {
			return true
		}
	}
	return false
}

// ---- texts ----

var msgs = map[string]map[string]string{
	"uk": {
		"issue.disk_full":                            "Диск %[1]s заповнений на %[2]s%%",
		"issue.inodes_full":                          "На диску %[1]s закінчуються inode (забагато файлів)",
		"issue.memory_low":                           "Закінчується оперативна пам’ять",
		"issue.security_updates":                     "Є оновлення безпеки системи: %[2]s. Встановити можна на сторінці «Оновлення».",
		"issue.reboot_required":                      "Після оновлень серверу потрібне перезавантаження",
		"issue.site_down":                            "Сайт %[1]s не відповідає: %[2]s",
		"issue.certs_expiring":                       "Сертифікатів, що спливають за 14 днів: %[2]s",
		"issue.agent_down":                           "Агент панелі не відповідає",
		"issue.service_failed":                       "Служба %[1]s впала",
		"issue.module_ends":                          "Модуль «%[1]s» вимкнеться після %[2]s. Щоб він працював далі, продовжте або придбайте його на сторінці «Модулі».",
		"issue.module_off":                           "Модуль «%[1]s» вимкнено: строк закінчився. Продовжити або прибрати його можна на сторінці «Модулі». Сайти працюють далі.",
		"issue.mail_paused":                          "Пересилання зі скриньки %[1]s призупинено: листи поверталися назад. Нові листи лишаються у скриньці. Причина: %[2]s. Відновити можна на сторінці «Пошта».",
		"mail_paused.loop":                           "листи ходять по колу",
		"fine.mail_paused":                           "Пересилання зі скриньки %[1]s більше не призупинено",
		"issue.mail_bounces":                         "Скринька %[1]s отримала %[2]s сповіщень про недоставку за 10 хвилин",
		"issue.mail_flood":                           "Забагато листів між двома адресами: %[1]s, %[2]s за 10 хвилин. Можливо, вони ходять по колу.",
		"issue.mail_relay":                           "SMTP-реле %[1]s відхиляє всі листи: %[2]s",
		"issue.docker_down":                          "Docker-застосунок %[1]s %[2]s",
		"fine.docker_down":                           "Docker-застосунок %[1]s знову працює",
		"docker.restarting":                          "не тримається: його контейнер раз у раз перезапускається",
		"docker.unhealthy":                           "не проходить власну перевірку стану",
		"docker.exited":                              "завершився з помилкою",
		"docker.newer":                               "Є новіші версії Docker-застосунків: %s. Оновити можна на сторінці «Docker».",
		"fine.disk_full":                             "На диску %[1]s знову є місце",
		"fine.inodes_full":                           "На диску %[1]s знову вистачає inode",
		"fine.memory_low":                            "Оперативної пам’яті знову достатньо",
		"fine.security_updates":                      "Оновлення безпеки встановлено",
		"fine.reboot_required":                       "Перезавантаження вже не потрібне",
		"fine.site_down":                             "Сайт %[1]s знову працює",
		"fine.agent_down":                            "Агент панелі знову відповідає",
		"fine.service_failed":                        "Служба %[1]s знову працює",
		"was":                                        "Було: %s",
		"why.no answer in 20 s":                      "немає відповіді за 20 с",
		"why.certificate expired":                    "строк сертифіката минув",
		"why.certificate is not valid for the site":  "сертифікат не підходить для цього сайту",
		"why.web server does not accept connections": "вебсервер не приймає з’єднань",
		"why.TLS error":                              "помилка TLS",
		"why.no such host":                           "домен не знайдено",
		"backup.failed":                              "Резервна копія «%s» не вдалася",
		"backup.partial":                             "Резервна копія «%s» зроблена частково",
		"backup.done":                                "Резервна копія «%s» готова: %s",
		"backup.shrunk":                              "Копія «%s» різко зменшилася",
		"backup.shrunk_text":                         "У новій копії %s, а в одній зі старіших %s. Перевірте сервер-джерело: можливо, дані на ньому стерто. Старі копії не видаляються, доки різниця лишається. Якщо так і має бути, видаліть великі старі копії вручну.",
		"backup.ask":                                 "Резервну копію «%s» пропонують відновити",
		"backup.ask_text":                            "Пропозиція від «%s». Нічого не зміниться, доки ви не дозволите це в панелі, на сторінці резервних копій.",
		"backup.check":                               "Перевірка копій «%s» знайшла проблему",
		"ssl.failed":                                 "Не вдалося оновити сертифікат %s",
		"login.new_ip":                               "Вхід у панель з нової адреси",
		"login.account":                              "Обліковий запис",
		"login.ip":                                   "Адреса",
		"login.browser":                              "Браузер",
		"login.not_you":                              "Якщо це не ви, змініть пароль і завершіть чужі сеанси в профілі.",
		"update.available":                           "Вийшла нова версія SOVA %s (у вас %s). Оновити можна на сторінці «Оновлення».",
		"update.done":                                "Панель оновлено до версії %s",
		"test":                                       "Перевірка зв’язку: сповіщення доходять ✅",
		"tg.unlinked":                                "Цей чат ще не підключено до панелі. Відкрийте в панелі «Сповіщення» → Telegram і натисніть «Підключити Telegram».",
		"tg.bad_code":                                "Посилання застаріло або вже використане. Створіть нове в панелі, на сторінці «Сповіщення».",
		"tg.code":                                    "Код для підключення сповіщень. Введіть його в панелі, на сторінці «Сповіщення»:",
		"tg.linked":                                  "Підключено до облікового запису %s.",
		"tg.menu_hint":                               "Оберіть, що показати:",
		"tg.refresh":                                 "Оновити",
		"tg.menu":                                    "Меню",
		"tg.v.status":                                "Стан",
		"tg.v.sites":                                 "Сайти",
		"tg.v.files":                                 "Нові файли",
		"tg.v.backups":                               "Бекапи",
		"tg.v.services":                              "Служби",
		"tg.v.top":                                   "Навантаження",
		"tg.uptime":                                  "Працює",
		"tg.cpu":                                     "Процесор",
		"tg.load":                                    "навантаження",
		"tg.mem":                                     "Пам’ять",
		"tg.disk":                                    "Диск",
		"tg.services_up":                             "Служби працюють",
		"tg.all_ok":                                  "Усе гаразд",
		"tg.none":                                    "Поки нічого немає.",
		"tg.mode.php_fpm":                            "PHP",
		"tg.mode.apache":                             "Apache + PHP",
		"tg.mode.static":                             "Статичний",
		"tg.mode.proxy":                              "Проксі",
		"tg.days_left":                               "ще %d дн.",
		"tg.expired":                                 "сплив",
		"tg.ssl_pending":                             "випускається",
		"tg.freq.daily":                              "щодня",
		"tg.freq.weekly":                             "щотижня",
		"tg.freq.manual":                             "вручну",
		"tg.last":                                    "Остання:",
		"tg.copies":                                  "копій",
		"tg.never":                                   "Ще не запускалась",
		"tg.top_hint":                                "PHP кожного власника за останню секунду, із лімітами плану",
		"deploy.done":                                "%s: розгорнуто",
		"deploy.failed":                              "%s: розгортання не вдалося",
		"sys.title":                                  "Сервер: зміни в системі (%d)",
		"sys.group":                                  "Сервер",
		"sys.hint":                                   "Якщо це не ви й не оновлення пакетів — перевірте сервер: так лишають «чорний хід» після злому.",
		"sys.ack":                                    "Це ми",
		"sys.kind.autostart":                         "автозапуск (cron, systemd, init)",
		"sys.kind.access":                            "вхід і права (sudo, SSH, PAM, ключі)",
		"sys.kind.preload":                           "завантажується в кожну програму",
		"sys.kind.startup":                           "виконується під час входу в shell",
		"sys.kind.account":                           "обліковий запис із доступом або правами root",
		"sys.kind.binary":                            "програма (ELF)",
		"sys.kind.script":                            "скрипт",
		"sys.kind.php":                               "PHP-код",
		"watch.title":                                "%s: нові файли, що можуть виконуватись (%d)",
		"watch.owner":                                "Власник",
		"watch.more":                                 "і ще %d",
		"watch.truncated":                            "Файлів забагато: показано не всі, решта — на сторінці «Файли під наглядом», без окремих повідомлень.",
		"watch.hint":                                 "Якщо це ви або ваша програма — позначте їх своїми в панелі, на сторінці «Нові файли». Якщо ні — перевірте сайт: так з’являються шкідливі скрипти.",
		"watch.ack":                                  "Це мої",
		"watch.acked":                                "Позначено як ваші: %d",
		"watch.none":                                 "Нових файлів немає ✅",
		"watch.kind.binary":                          "програма (ELF)",
		"watch.kind.script":                          "скрипт",
		"watch.kind.webconf":                         "налаштування веб-сервера",
		"watch.kind.phpconf":                         "налаштування PHP",
		"watch.kind.autostart":                       "запускається саме або під час входу",
		"watch.kind.php_in_image":                    "PHP-код усередині зображення",
		"watch.list_hint":                            "Не переглянуті файли. ✏️ — змінений, решта нові.",
		"error":                                      "Помилка",
		"billing.thanks":                             "✅ Оплату отримано, хостинг оплачено до %s. Дякуємо!",
		"billing.client_paid":                        "💳 Клієнт <b>%s</b> повідомив про оплату.",
		"billing.suspended":                          "⛔ Клієнт <b>%s</b> не сплатив вчасно: вимкнено сайтів: %d.",
		"billing.client_paid_invoice":                "💳 Клієнт <b>%s</b> повідомив про оплату рахунку %s на %s. Підтвердіть на сторінці «Білінг».",
		"billing.online_paid":                        "💳 Онлайн-оплата: <b>%s</b>, рахунок %s, %s через %s. Зараховано.",
		"billing.online_test":                        "🧪 Тестова оплата пройшла: %s через %s від <b>%s</b>, рахунок %s. Грошей не було, рахунок не зараховано.",
		"antispam.listed":                            "⚠️ <b>%s</b>: адреса %s потрапила в чорний список: %s. Листи з сервера можуть не доходити. Подробиці в «Антиспам».",
		"antispam.unlisted":                          "✅ <b>%s</b>: адреси %s більше немає в чорному списку: %s.",
		"antispam.digest":                            "Затримано листів за добу: %d",
		"antispam.digest_hello":                      "Доброго ранку!",
		"antispam.digest_body":                       "Ці листи антиспам вважає спамом. Вони лежать у папці «Спам» (Junk), крім тих, що позначені як відхилені.",
		"antispam.digest_note":                       "Потрібний лист перенесіть із «Спаму» до «Вхідних»: наступні листи від цього відправника прийдуть одразу.",
		"antispam.no_subject":                        "(без теми)",
		"antispam.refused":                           "відхилено",
		"security.access_open":                       "⚠️ Доступ по SSH для <b>%s</b> треба закрити, але сервер цього ще не зробив: %s. Панель пробує знову кожні 5 хвилин.",
		"billing.online_review":                      "⚠️ Прийшло %s через %s від <b>%s</b>, але рахунок %s уже закрито або сума інша. Поверніть гроші або зарахуйте їх самі на сторінці «Білінг».",
		"billing.pay_text":                           "Хостинг, рахунок %s (%s)",
		"billing.plan_change":                        "Клієнт <b>%s</b> переходить на тариф «%s»: виставлено рахунок %s.",
		"billing.not_received":                       "Оплату за рахунком %s поки не отримано. Перевірте платіж або напишіть нам.",
		"billing.invoice":                            "🧾 Рахунок %s на %s: %s. Оплатити до %s.",
		"billing.order":                              "🛒 Нове замовлення: <b>%s</b> (%s), тариф «%s».",
		"billing.signup":                             "🛒 Новий клієнт: %s (%s), тариф «%s». Рахунок виставлено, хостинг увімкнеться після оплати.",
		"virus.found":                                "%s: антивірус знайшов файлів: %d",
		"virus.where":                                "Саме нічого не видаляється. Перегляньте й вирішіть на сторінці «Нові файли».",
		"traffic.80":                                 "Використано понад 80%% місячного трафіку за планом: %s із %s.",
		"traffic.100":                                "Місячний трафік за планом вичерпано: %s із %s. Сайти працюють далі.",
		"traffic.client":                             "Клієнт %s використав увесь трафік за планом: %s із %s. Сайти працюють далі.",
		"mail.hello":                                 "Вітаємо!",
		"mail.hello_name":                            "Вітаємо, %s!",
		"mail.footer_billing":                        "Цей лист надіслано автоматично. %s",
		"mail.invoice_title":                         "Рахунок №%s",
		"mail.invoice_due":                           "До сплати",
		"mail.invoice_period":                        "Період продовження",
		"mail.invoice_account":                       "Відкрити кабінет",
		"mail.invoice_support":                       "Щоб дізнатися реквізити для оплати, зверніться до підтримки.",
		"mail.invoice_online":                        "Відкрийте кабінет і виберіть спосіб оплати біля рахунку.",
		"mail.invoice_methods":                       "Оплата онлайн",
		"mail.invoice_test":                          "тест",
		"mail.open_invoice":                          "Відкрити рахунок",
		"mail.open":                                  "Відкрити панель",
		"support.answer":                             "Підтримка SOVA відповіла: №%d",
		"support.file":                               "Додано файл.",
		"support.closed":                             "Підтримка SOVA закрила звернення №%d",
		"support.closed_hint":                        "Якщо питання лишилося, напишіть у цьому ж зверненні, і воно відкриється знову.",
		"support.open":                               "Відкрити звернення",
		"support.footer":                             "Ви просили повідомляти поштою про відповіді на це звернення. Вимкнути можна на його сторінці в панелі %s.",
		"mail.more":                                  "Подробиці — у панелі.",
		"mail.login":                                 "Логін",
		"mail.password":                              "Пароль",
		"mail.panel":                                 "Панель",
		"mail.access_title":                          "Ваш доступ до панелі керування",
		"mail.access_note":                           "Пароль отримаєте від адміністратора окремо.",
		"mail.plan":                                  "Тариф",
		"mail.test_body":                             "Якщо ви читаєте цей лист, пошта з сервера доходить. Вибрані в панелі сповіщення приходитимуть на цю адресу.",
		"mail.sample_title":                          "Так виглядатимуть ваші листи",
		"mail.sample_body":                           "Логотип, назва й колір беруться з оформлення панелі. Нижче приклад даних, які отримує клієнт.",
		"mail.month_title":                           "%s: звіт за %s",
		"mail.month_body":                            "У вкладеному файлі: скільки людей було на сайті, звідки вони прийшли, що дивилися і як працював сервер.",
		"mail.month_note":                            "Звіт надходить 1-го числа. Вимкнути його можна в панелі: Аналітика → Звіти.",
		"mail.sample_plan":                           "Старт",
		"mail.footer":                                "Це повідомлення надіслала панель керування %s. Які сповіщення приходять на пошту, можна змінити в панелі, на сторінці «Сповіщення».",
	},
	"en": {
		"issue.disk_full":                            "Disk %[1]s is %[2]s%% full",
		"issue.inodes_full":                          "Disk %[1]s is running out of inodes (too many files)",
		"issue.memory_low":                           "Memory is running out",
		"issue.security_updates":                     "System security updates are waiting: %[2]s. Install them on the Updates page.",
		"issue.reboot_required":                      "The server needs a reboot after updates",
		"issue.site_down":                            "Site %[1]s does not answer: %[2]s",
		"issue.certs_expiring":                       "Certificates expiring within 14 days: %[2]s",
		"issue.agent_down":                           "The panel agent does not answer",
		"issue.service_failed":                       "Service %[1]s failed",
		"issue.module_ends":                          "The module “%[1]s” stops after %[2]s. To keep it, renew or buy it on the Modules page.",
		"issue.module_off":                           "The module “%[1]s” is off: its term is over. Renew or remove it on the Modules page. The sites keep working.",
		"issue.mail_paused":                          "Forwarding from %[1]s is paused: letters kept coming back. New letters stay in the mailbox. Reason: %[2]s. You can resume it on the Mail page.",
		"mail_paused.loop":                           "letters go round in a loop",
		"fine.mail_paused":                           "Forwarding from %[1]s is no longer paused",
		"issue.mail_bounces":                         "Mailbox %[1]s received %[2]s delivery failure notices in 10 minutes",
		"issue.mail_flood":                           "Too many letters between two addresses: %[1]s, %[2]s in 10 minutes. They may be going round in a loop.",
		"issue.mail_relay":                           "The SMTP relay %[1]s refuses every letter: %[2]s",
		"issue.docker_down":                          "Docker app %[1]s %[2]s",
		"fine.docker_down":                           "Docker app %[1]s works again",
		"docker.restarting":                          "does not hold: its container keeps restarting",
		"docker.unhealthy":                           "fails its own health check",
		"docker.exited":                              "ended with an error",
		"docker.newer":                               "Newer versions of Docker apps are out: %s. Update them on the Docker page.",
		"fine.disk_full":                             "Disk %[1]s has room again",
		"fine.inodes_full":                           "Disk %[1]s has enough inodes again",
		"fine.memory_low":                            "There is enough memory again",
		"fine.security_updates":                      "Security updates are installed",
		"fine.reboot_required":                       "A reboot is no longer needed",
		"fine.site_down":                             "Site %[1]s works again",
		"fine.agent_down":                            "The panel agent answers again",
		"fine.service_failed":                        "Service %[1]s works again",
		"why.no answer in 20 s":                      "no answer in 20 s",
		"why.certificate expired":                    "certificate expired",
		"why.certificate is not valid for the site":  "certificate is not valid for the site",
		"why.web server does not accept connections": "web server does not accept connections",
		"why.TLS error":                              "TLS error",
		"why.no such host":                           "no such host",
		"was":                                        "It was: %s",
		"backup.failed":                              "Backup “%s” failed",
		"backup.partial":                             "Backup “%s” is partial",
		"backup.done":                                "Backup “%s” is done: %s",
		"backup.shrunk":                              "Backup “%s” shrank sharply",
		"backup.shrunk_text":                         "The new copy holds %s, an older one %s. Look at the source server: its data may have been wiped. Older copies are not removed while the difference remains. If it is as it should be, delete the big old copies yourself.",
		"backup.ask":                                 "A backup of “%s” is offered for restoring",
		"backup.ask_text":                            "The offer is from “%s”. Nothing changes until you allow it in the panel, on the backups page.",
		"backup.check":                               "The check of backups “%s” found a problem",
		"ssl.failed":                                 "Could not renew the certificate of %s",
		"login.new_ip":                               "Panel sign-in from a new address",
		"login.account":                              "Account",
		"login.ip":                                   "Address",
		"login.browser":                              "Browser",
		"login.not_you":                              "If it was not you, change the password and end other sessions in your profile.",
		"update.available":                           "SOVA %s is out (you have %s). Update it on the Updates page.",
		"update.done":                                "The panel was updated to %s",
		"test":                                       "Test message: notifications reach you ✅",
		"tg.unlinked":                                "This chat is not linked to the panel yet. In the panel open Notifications → Telegram and link it there.",
		"tg.bad_code":                                "The link has expired or was already used. Make a new one in the panel, on the Notifications page.",
		"tg.code":                                    "The code to link notifications. Enter it in the panel, on the Notifications page:",
		"tg.linked":                                  "Linked to the account %s.",
		"tg.menu_hint":                               "Choose what to show:",
		"tg.refresh":                                 "Refresh",
		"tg.menu":                                    "Menu",
		"tg.v.status":                                "Status",
		"tg.v.sites":                                 "Sites",
		"tg.v.files":                                 "New files",
		"tg.v.backups":                               "Backups",
		"tg.v.services":                              "Services",
		"tg.v.top":                                   "Load",
		"tg.uptime":                                  "Up",
		"tg.cpu":                                     "CPU",
		"tg.load":                                    "load",
		"tg.mem":                                     "Memory",
		"tg.disk":                                    "Disk",
		"tg.services_up":                             "Services running",
		"tg.all_ok":                                  "All good",
		"tg.none":                                    "Nothing yet.",
		"tg.mode.php_fpm":                            "PHP",
		"tg.mode.apache":                             "Apache + PHP",
		"tg.mode.static":                             "Static",
		"tg.mode.proxy":                              "Proxy",
		"tg.days_left":                               "%d days left",
		"tg.expired":                                 "expired",
		"tg.ssl_pending":                             "being issued",
		"tg.freq.daily":                              "daily",
		"tg.freq.weekly":                             "weekly",
		"tg.freq.manual":                             "manual",
		"tg.last":                                    "Last:",
		"tg.copies":                                  "copies",
		"tg.never":                                   "Has not run yet",
		"tg.top_hint":                                "Each owner's PHP over the last second, with the plan's limits",
		"deploy.done":                                "%s: deployed",
		"deploy.failed":                              "%s: the deploy failed",
		"sys.title":                                  "Server: system changes (%d)",
		"sys.group":                                  "Server",
		"sys.hint":                                   "If this was not you or a package update, check the server: this is how a way back in is left after a break-in.",
		"sys.ack":                                    "It was us",
		"sys.kind.autostart":                         "starts by itself (cron, systemd, init)",
		"sys.kind.access":                            "sign-in and rights (sudo, SSH, PAM, keys)",
		"sys.kind.preload":                           "loaded into every program",
		"sys.kind.startup":                           "runs when a shell starts",
		"sys.kind.account":                           "an account that can sign in or is root",
		"sys.kind.binary":                            "program (ELF)",
		"sys.kind.script":                            "script",
		"sys.kind.php":                               "PHP code",
		"watch.title":                                "%s: new files that can run (%d)",
		"watch.owner":                                "Owner",
		"watch.more":                                 "and %d more",
		"watch.truncated":                            "Too many files: not all are shown; the rest are on the Watched files page, without a message each.",
		"watch.hint":                                 "If it was you or a program of yours, mark them as yours in the panel, on the “New files” page. If not, check the site: this is how malicious scripts show up.",
		"watch.ack":                                  "Mine",
		"watch.acked":                                "Marked as yours: %d",
		"watch.none":                                 "No new files ✅",
		"watch.kind.binary":                          "program (ELF)",
		"watch.kind.script":                          "script",
		"watch.kind.webconf":                         "web server settings",
		"watch.kind.phpconf":                         "PHP settings",
		"watch.kind.autostart":                       "starts by itself or at sign-in",
		"watch.kind.php_in_image":                    "PHP code inside an image",
		"watch.list_hint":                            "Files nobody looked at yet. ✏️ marks changed ones, the rest are new.",
		"error":                                      "Error",
		"billing.thanks":                             "✅ Payment received: hosting is paid until %s. Thank you!",
		"billing.client_paid":                        "💳 Client <b>%s</b> says they have paid.",
		"billing.client_paid_invoice":                "💳 Client <b>%s</b> says invoice %s for %s is paid. Confirm it on the Billing page.",
		"billing.online_paid":                        "💳 Online payment: <b>%s</b>, invoice %s, %s by %s. Recorded.",
		"billing.online_test":                        "🧪 A test payment went through: %s by %s from <b>%s</b>, invoice %s. No money moved, the invoice is not paid.",
		"antispam.listed":                            "⚠️ <b>%s</b>: the address %s is now on a blacklist: %s. Letters from the server may not arrive. See Antispam.",
		"antispam.unlisted":                          "✅ <b>%s</b>: the address %s is off the blacklist: %s.",
		"antispam.digest":                            "Letters held back in a day: %d",
		"antispam.digest_hello":                      "Good morning!",
		"antispam.digest_body":                       "Antispam takes these letters for spam. They are in the Junk folder, except those marked as refused.",
		"antispam.digest_note":                       "Move a letter you need from Junk to the inbox: the next ones from its sender will come straight in.",
		"antispam.no_subject":                        "(no subject)",
		"antispam.refused":                           "refused",
		"security.access_open":                       "⚠️ SSH access of <b>%s</b> has to be closed, but the server has not done it yet: %s. The panel tries again every 5 minutes.",
		"billing.online_review":                      "⚠️ %s came by %s from <b>%s</b>, but invoice %s is closed or the sum differs. Refund it or record it yourself on the Billing page.",
		"billing.pay_text":                           "Hosting, invoice %s (%s)",
		"billing.plan_change":                        "Client <b>%s</b> moves to plan “%s”: invoice %s issued.",
		"billing.not_received":                       "The payment for invoice %s has not arrived yet. Check it or write to us.",
		"billing.invoice":                            "🧾 Invoice %s for %s: %s. Due by %s.",
		"billing.order":                              "🛒 New order: <b>%s</b> (%s), plan “%s”.",
		"billing.signup":                             "🛒 New client: %s (%s), plan %s. Invoiced; hosting opens with the payment.",
		"virus.found":                                "%s: the antivirus found files: %d",
		"virus.where":                                "Nothing is deleted by itself. Look at them and decide on the “New files” page.",
		"traffic.80":                                 "Over 80%% of the plan's monthly traffic is used: %s of %s.",
		"traffic.100":                                "The plan's monthly traffic is used up: %s of %s. The sites go on.",
		"traffic.client":                             "Client %s has used all the traffic of the plan: %s of %s. The sites go on.",
		"mail.hello":                                 "Hello!",
		"mail.hello_name":                            "Hello, %s!",
		"mail.footer_billing":                        "This message was sent automatically. %s",
		"mail.invoice_title":                         "Invoice %s",
		"mail.invoice_due":                           "Amount due",
		"mail.invoice_period":                        "Renewal period",
		"mail.invoice_account":                       "Open account",
		"mail.invoice_support":                       "Contact support for payment instructions.",
		"mail.invoice_online":                        "Open your account and choose a payment method next to the invoice.",
		"mail.invoice_methods":                       "Pay online",
		"mail.invoice_test":                          "test",
		"mail.open_invoice":                          "Open invoice",
		"mail.open":                                  "Open the panel",
		"support.answer":                             "SOVA support has answered: No. %d",
		"support.file":                               "A file is attached.",
		"support.closed":                             "SOVA support has closed request No. %d",
		"support.closed_hint":                        "If something is still unclear, write in the same request and it opens again.",
		"support.open":                               "Open the request",
		"support.footer":                             "You asked for answers to this request by e-mail. This can be turned off on its page in %s.",
		"mail.more":                                  "The details are in the panel.",
		"mail.login":                                 "Login",
		"mail.password":                              "Password",
		"mail.panel":                                 "Panel",
		"mail.access_title":                          "Your access to the control panel",
		"mail.access_note":                           "Your administrator will provide the password separately.",
		"mail.plan":                                  "Plan",
		"mail.test_body":                             "If you are reading this, mail from the server arrives. The notices chosen in the panel will come to this address.",
		"mail.sample_title":                          "This is how your e-mails look",
		"mail.sample_body":                           "The logo, name and colour are those of the panel. Below is an example of what a client is sent.",
		"mail.month_title":                           "%s: report for %s",
		"mail.month_body":                            "In the attached file: how many people visited the site, where they came from, what they looked at and how the server did.",
		"mail.month_note":                            "The report comes on the 1st of each month. To stop it, open Analytics → Reports in the panel.",
		"mail.sample_plan":                           "Starter",
		"mail.footer":                                "Sent by the control panel %s. Which notices come by e-mail can be changed in the panel, on the Notifications page.",
		"billing.suspended":                          "⛔ Client <b>%s</b> did not pay in time: sites switched off: %d.",
	},
}

func tr(lang, key string, args ...any) string {
	m, ok := msgs[lang]
	if !ok {
		m = msgs["en"]
	}
	f, ok := m[key]
	if !ok {
		f = msgs["en"][key]
	}
	if len(args) == 0 || !strings.Contains(f, "%") {
		// Some texts take no values (memory_low); Sprintf would append
		// "%!(EXTRA …)" for the unused ones.
		return f
	}
	return fmt.Sprintf(f, args...)
}

func esc(s string) string { return html.EscapeString(s) }

func issueText(lang string, i Issue) string {
	return tr(lang, "issue."+i.Code, i.Target, issueValue(lang, i))
}

// issueValue is the issue's detail in words: the monitor's reasons are kept
// in English, dates as the site gives them.
func issueValue(lang string, i Issue) string {
	switch i.Code {
	case "site_down":
		if m, ok := msgs[lang]["why."+i.Value]; ok {
			return m
		}
	case "mail_paused":
		if i.Value == "" {
			return tr(lang, "mail_paused.loop")
		}
	case "docker_down":
		if m, ok := msgs[lang]["docker."+i.Value]; ok {
			return m
		}
	case "module_ends":
		if t, err := time.Parse("2006-01-02", i.Value); err == nil {
			return t.Format("02.01.2006")
		}
	}
	return i.Value
}

// fineText says that an issue is over: what works again, then what was wrong.
func fineText(lang string, i Issue) string {
	was := issueText(lang, i)
	if i.Code == "site_down" || i.Code == "docker_down" {
		was = issueValue(lang, i)
	}
	return "✅ <b>" + esc(tr(lang, "fine."+i.Code, i.Target)) + "</b>\n" + esc(tr(lang, "was", was))
}

// ---- watcher ----

// notifyOwner tells a client their own site is down or back.
func (s *Server) notifyOwner(i Issue, text func(string) string) {
	var owner int64
	var role string
	if i.Code == "docker_down" {
		if s.db.QueryRow(`SELECT user_id FROM docker_apps WHERE name = ? AND user_id IS NOT NULL`, i.Target).Scan(&owner) == nil {
			s.notify(notice{Cat: "sites", Users: []int64{owner}, Text: text})
		}
		return
	}
	if i.Code == "mail_paused" || i.Code == "mail_bounces" {
		_, domain, _ := strings.Cut(i.Target, "@")
		if s.db.QueryRow(`SELECT u.id, u.role FROM mail_domains d JOIN users u ON u.id = d.user_id WHERE d.name = ?`, domain).Scan(&owner, &role) == nil && role != "admin" {
			s.notify(notice{Cat: "sites", Users: []int64{owner}, Text: text})
		}
		return
	}
	if i.Code != "site_down" {
		return
	}
	if s.db.QueryRow(`SELECT u.id, u.role FROM sites x JOIN sysusers o ON o.id = x.sysuser_id JOIN users u ON u.id = o.panel_user_id
		WHERE x.domain = ?`, i.Target).Scan(&owner, &role) != nil || role == "admin" {
		return
	}
	s.notify(notice{Cat: "sites", Users: []int64{owner}, Text: text})
}

// An issue that comes back within flapQuiet of clearing is announced only
// when it has lasted flapHold: a flapping site sends two messages, not forty.
const (
	flapQuiet = 30 * 60
	flapHold  = 10 * 60
)

// watch turns changes of the server's state into notifications, once a
// minute: issues that appear or clear, finished backups, failed renewals
// and new releases. What is already wrong when the panel starts is not news.
func (s *Server) watch(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(90 * time.Second):
	}
	s.notifyUpdated()
	prev := map[string]Issue{}
	sent := map[string]bool{}        // announced and not yet cleared
	sentLevel := map[string]string{} // the level last announced
	seenAt := map[string]int64{}     // when it appeared
	quietUntil := map[string]int64{} // cleared lately: a return waits flapHold
	first := true
	since := time.Now().Unix()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		now := time.Now().Unix()
		if !first { // what it stops is news
			s.mailWatchOnce(ctx)
		}
		issues, _ := s.systemIssues(ctx, sysinfo.Collect(), true)
		cur := map[string]Issue{}
		for _, i := range issues {
			// A disk that goes from 86% to 87% is the same issue.
			cur[i.Code+"|"+i.Target] = i
		}
		if !first {
			for k, i := range cur {
				if _, ok := prev[k]; !ok {
					seenAt[k] = now
				}
				// Known, unless it got worse (a disk from 85% to 95%).
				if sent[k] && !(i.Level == "critical" && sentLevel[k] != "critical") {
					continue
				}
				// Back soon after it cleared: news only once it lasts.
				if !sent[k] && now < quietUntil[k] && now-seenAt[k] < flapHold {
					continue
				}
				sent[k] = true
				sentLevel[k] = i.Level
				i := i
				icon := "⚠️"
				if i.Level == "critical" {
					icon = "🔴"
				}
				s.notify(notice{Cat: "server", Admins: true, Text: func(l string) string {
					return icon + " <b>" + esc(issueText(l, i)) + "</b>"
				}})
				s.notifyOwner(i, func(l string) string { return icon + " <b>" + esc(issueText(l, i)) + "</b>" })
			}
			for k, i := range prev {
				if _, ok := cur[k]; ok {
					continue
				}
				delete(seenAt, k)
				if !sent[k] {
					continue // never announced: nothing to call off
				}
				delete(sent, k)
				delete(sentLevel, k)
				quietUntil[k] = now + flapQuiet
				// No "fine" text: not worth a message (or, as with a module
				// that has stopped, not good news).
				if _, ok := msgs["en"]["fine."+i.Code]; ok && (i.Code != "site_down" || s.siteWatched(i.Target)) {
					i := i
					text := func(l string) string { return fineText(l, i) }
					s.notify(notice{Cat: "server", Admins: true, Silent: true, Text: text})
					s.notifyOwner(i, text)
				}
			}
		} else {
			for k := range cur {
				sent[k], seenAt[k] = true, now // already known at the start
			}
		}
		prev, first = cur, false
		// [since, now): each moment is looked at once.
		s.watchBackups(since, now)
		s.watchCerts(since, now)
		s.watchRelease()
		since = now
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Server) watchBackups(since, now int64) {
	rows, err := s.db.Query(`SELECT COALESCE(p.name, b.run), b.status, b.size, b.error, b.user_id FROM backups b LEFT JOIN backup_plans p ON p.id = b.plan_id
		WHERE b.finished_at >= ? AND b.finished_at < ? AND b.status IN ('done', 'partial', 'failed') AND b.error != 'interrupted'`, since, now)
	if err != nil {
		return
	}
	type run struct {
		name, status, errText string
		size                  int64
		user                  *int64
	}
	var list []run
	for rows.Next() {
		var x run
		if rows.Scan(&x.name, &x.status, &x.size, &x.errText, &x.user) == nil {
			list = append(list, x)
		}
	}
	rows.Close()
	for _, x := range list {
		x := x
		n := notice{Cat: "backups", Admins: x.user == nil, Silent: x.status == "done", Text: func(l string) string {
			switch x.status {
			case "done":
				return "💾 " + esc(tr(l, "backup.done", x.name, sizeText(l, x.size)))
			case "partial":
				return "🟠 <b>" + esc(tr(l, "backup.partial", x.name)) + "</b>\n" + esc(clip(x.errText, 600))
			}
			return "🔴 <b>" + esc(tr(l, "backup.failed", x.name)) + "</b>\n" + esc(clip(x.errText, 600))
		}}
		if x.user != nil { // a client's own copy is their news
			n.Users = []int64{*x.user}
		}
		s.notify(n)
	}
}

// watchCerts reports certificates that failed in [since, now): updated_at is
// set together with the error, when the attempt ends.
func (s *Server) watchCerts(since, now int64) {
	for _, n := range s.certFailures(since, now) {
		s.notify(n)
	}
}

// certFailures: a request somebody made for their own site is their news only;
// administrators also hear of failed renewals and of sites nobody else owns.
func (s *Server) certFailures(since, now int64) []notice {
	rows, err := s.db.Query(`SELECT s.domain, c.error, u.panel_user_id, COALESCE(p.role, ''),
		COALESCE((SELECT kind FROM tasks WHERE site_id = s.id AND kind LIKE 'ssl.%' ORDER BY id DESC LIMIT 1), '')
		FROM certificates c JOIN sites s ON s.id = c.site_id JOIN sysusers u ON u.id = s.sysuser_id
		LEFT JOIN users p ON p.id = u.panel_user_id
		WHERE c.status = 'error' AND c.updated_at >= ? AND c.updated_at < ?`, since, now)
	if err != nil {
		s.log.Warn("certificate failures", "error", err)
		return nil
	}
	defer rows.Close()
	var list []notice
	for rows.Next() {
		var domain, errText, role, kind string
		var owner *int64
		if rows.Scan(&domain, &errText, &owner, &role, &kind) != nil {
			continue
		}
		n := notice{Cat: "ssl", Admins: owner == nil || role == "admin" || kind == "ssl.renew", Text: func(l string) string {
			return "🔒 <b>" + esc(tr(l, "ssl.failed", domain)) + "</b>\n" + esc(clip(errText, 600))
		}}
		if owner != nil {
			n.Users = []int64{*owner}
		}
		list = append(list, n)
	}
	return list
}

// watchRelease tells administrators about a new release, once per version.
func (s *Server) watchRelease() {
	latest, _, _ := latestRelease(context.Background(), 6*time.Hour)
	if latest == "" || !update.Newer(latest, buildinfo.Version) {
		return
	}
	var told string
	s.getSetting("notified_release", &told)
	if told == latest {
		return
	}
	_ = s.setSetting("notified_release", latest)
	s.notify(notice{Cat: "updates", Admins: true, Silent: true, Text: func(l string) string {
		return "🆕 " + esc(tr(l, "update.available", latest, buildinfo.Version))
	}})
}

// notifyUpdated tells administrators the panel now runs a new version.
func (s *Server) notifyUpdated() {
	var last string
	s.getSetting("notified_version", &last)
	if last == buildinfo.Version {
		return
	}
	_ = s.setSetting("notified_version", buildinfo.Version)
	if last == "" {
		return // a fresh install
	}
	s.notify(notice{Cat: "updates", Admins: true, Silent: true, Text: func(l string) string {
		return "🦉 " + esc(tr(l, "update.done", buildinfo.Version))
	}})
}

// notifyLogin tells a user about a sign-in from an address their account has
// not signed in from before.
func (s *Server) notifyLogin(u *User, ip, ua string) {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM audit WHERE user_id = ? AND action = 'login' AND ok = 1 AND ip = ?`, u.ID, ip).Scan(&n)
	if n > 0 {
		return
	}
	login := u.Login
	s.notify(notice{Cat: "security", Users: []int64{u.ID}, Text: func(l string) string {
		return "🔑 <b>" + esc(tr(l, "login.new_ip")) + "</b>\n" +
			esc(tr(l, "login.account")) + ": <code>" + esc(login) + "</code>\n" +
			esc(tr(l, "login.ip")) + ": <code>" + esc(ip) + "</code>\n" +
			esc(tr(l, "login.browser")) + ": " + esc(clip(ua, 120)) + "\n\n" +
			esc(tr(l, "login.not_you"))
	}})
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func sizeText(lang string, n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	if lang == "uk" {
		units = []string{"Б", "КБ", "МБ", "ГБ", "ТБ"}
	}
	f, i := float64(n), 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d %s", n, units[0])
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}
