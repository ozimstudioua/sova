// Mail relay services: their SMTP settings, filled in when one is chosen.
// Port 2525 is open on most hosts that block 25, 587 and 465; every service
// here takes it with STARTTLS (Amazon SES: 2587).
export const relays = [
  { id: 'sendpulse', name: 'SendPulse', host: 'smtp-pulse.com', port: 2525, url: 'https://sendpulse.ua/knowledge-base/smtp/setup-smtp-server' },
  { id: 'brevo', name: 'Brevo', host: 'smtp-relay.brevo.com', port: 2525, url: 'https://help.brevo.com/hc/en-us/articles/7924908994450' },
  { id: 'smtp2go', name: 'SMTP2GO', host: 'mail.smtp2go.com', port: 2525, url: 'https://developers.smtp2go.com/docs/smtp-relay' },
  { id: 'mailgun', name: 'Mailgun', host: 'smtp.mailgun.org', port: 2525, url: 'https://documentation.mailgun.com/docs/mailgun/user-manual/sending-messages/send-smtp' },
  { id: 'mailgun_eu', name: 'Mailgun (EU)', host: 'smtp.eu.mailgun.org', port: 2525, url: 'https://documentation.mailgun.com/docs/mailgun/user-manual/sending-messages/send-smtp' },
  { id: 'sendgrid', name: 'SendGrid', host: 'smtp.sendgrid.net', port: 2525, user: 'apikey', url: 'https://www.twilio.com/docs/sendgrid/for-developers/sending-email/integrating-with-the-smtp-api' },
  { id: 'postmark', name: 'Postmark', host: 'smtp.postmarkapp.com', port: 2525, url: 'https://postmarkapp.com/developer/user-guide/send-email-with-smtp' },
  { id: 'ses', name: 'Amazon SES', host: 'email-smtp.eu-central-1.amazonaws.com', port: 2587, url: 'https://docs.aws.amazon.com/ses/latest/dg/smtp-credentials.html' },
];

// relayOf finds the service of a saved host.
export function relayOf(host) {
  if (!host) return 'sendpulse';
  if (/^email-smtp\.[a-z0-9-]+\.amazonaws\.com$/.test(host)) return 'ses';
  return relays.find((r) => r.host === host)?.id || 'other';
}
