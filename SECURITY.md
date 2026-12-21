# Security

Found a vulnerability in SOVA? Please do not open a public issue: write
privately in Telegram, [@sovaping_bot](https://t.me/sovaping_bot), with what you
found and how to reproduce it. Fixes ship as a new release; servers with
automatic updates get it the next night.

Знайшли вразливість у SOVA? Не відкривайте публічний issue: напишіть особисто
в Telegram, [@sovaping_bot](https://t.me/sovaping_bot), що саме і як це відтворити.

Releases are signed with an Ed25519 key kept offline by the maintainer: servers and
the installer refuse a release whose `SHA256SUMS.sig` does not verify; the
public keys are in `internal/release/keys.txt`.

Релізи підписані ключем Ed25519, який зберігається лише в автора: сервери й
встановлювач відмовляються ставити реліз без правильного підпису.
