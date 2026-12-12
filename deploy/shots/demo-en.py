# Turns the demo server's made-up data into English, for the English pictures.
# shots.mjs runs it on the demo server; restoring the snapshot brings the
# Ukrainian data back.
import json, sqlite3

WORDS = {
    'Марія': 'Maria', 'Вербицька': 'Verbytska', 'Олена': 'Olena', 'Коваль': 'Koval', 'Андрій': 'Andrii', 'Мельник': 'Melnyk',
    'Марія Вербицька': 'Maria Verbytska', 'Андрій Мельник': 'Andrii Melnyk', 'Ірина Савчук': 'Iryna Savchuk',
    'Щотижня, із шифруванням': 'Weekly, encrypted', 'Щоночі': 'Nightly',
    'Каталог': 'Catalogue', 'Магазин': 'Shop', 'Карта сайту': 'Sitemap', 'Черга замовлень': 'Order queue',
    'Підбір паролів': 'Password guessing',
    'Ми отримали ваше замовлення': 'We have your order', 'Дякуємо! Відповімо протягом години.': 'Thank you! We will answer within an hour.',
    'Замовлення': 'Orders', 'Студія': 'Studio', 'Адміністратор': 'Administrator',
    'Дизайнер': 'Designer', 'Підрядник': 'Contractor', 'Фотограф, лише фото': 'Photographer, photos only',
    'Бізнес': 'Business', 'Старт': 'Starter',
    'Для вебстудій і агентств': 'For web studios and agencies', 'Для одного сайту': 'For a single site', 'Магазин або кілька сайтів': 'A shop or a few sites',
    'Магазин квітів, переїжджаємо з іншого хостингу': 'A flower shop moving from another hosting',
}
COLUMNS = [('users', 'first_name'), ('users', 'last_name'), ('tasks', 'target'), ('databases', 'comment'), ('cron_jobs', 'comment'),
           ('backup_plans', 'name'), ('firewall_rules', 'comment'), ('mail_boxes', 'auto_subject'), ('mail_boxes', 'auto_body'),
           ('mail_boxes', 'note'), ('ftp_accounts', 'comment'), ('hosting_plans', 'name'), ('hosting_plans', 'description'),
           ('invoices', 'plan_name'), ('billing_orders', 'name'), ('billing_orders', 'plan_name'), ('billing_orders', 'comment')]
# Hryvnia prices of the demo plans, in euros; all in hundredths.
PRICES = {12000: 300, 25000: 600, 60000: 1400}

db = sqlite3.connect('/var/lib/sova/panel.db', timeout=10)
with db:
    for table, column in COLUMNS:
        for uk, en in WORDS.items():
            db.execute(f'UPDATE {table} SET {column} = ? WHERE {column} = ?', (en, uk))
    for table, column in [('hosting_plans', 'price'), ('invoices', 'amount'), ('payments', 'amount')]:
        for uah, eur in PRICES.items():
            db.execute(f'UPDATE {table} SET {column} = ? WHERE {column} = ?', (eur, uah))
    for table in ('invoices', 'payments', 'payments_archive'):
        db.execute(f"UPDATE {table} SET currency = '€' WHERE currency = 'грн'")
    for key, value in db.execute("SELECT key, value FROM settings WHERE value LIKE '%\"currency\"%'").fetchall():
        b = json.loads(value)
        b['currency'] = '€'
        b['message'] = ('Hello, {name}!\n\nHosting ({plan}) is paid until {date}. Price: {price} a month.\n\n'
                        'You can pay by transfer to the card:\n0000 0000 0000 0000 (Name Surname)\n'
                        'Put your login in the payment reference: {login}\n\nThank you!')
        db.execute('UPDATE settings SET value = ? WHERE key = ?', (json.dumps(b, ensure_ascii=False), key))
    # monopay counts in hryvnias only, and its button would say so.
    for (value,) in db.execute("SELECT value FROM settings WHERE key = 'pay_online'").fetchall():
        p = json.loads(value)
        p['mono']['on'] = False
        db.execute("UPDATE settings SET value = ? WHERE key = 'pay_online'", (json.dumps(p),))
