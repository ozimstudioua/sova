<script>
  import NoticeTable from '../components/NoticeTable.svelte';
  import TelegramCard from '../components/TelegramCard.svelte';
  import MailCard from '../components/MailCard.svelte';
  import { t } from '../lib/i18n.svelte.js';

  let n = $state(0); // Telegram was linked or unlinked: the table reads it again
</script>

<div class="page narrow">
  <div class="page-head"><p>{t('ntc.intro')}</p></div>
  {#key n}<NoticeTable />{/key}
  <TelegramCard cats={false} onlink={() => n++} />
  <MailCard cats={false} />
</div>

<style>
  .narrow {
    max-width: 760px;
  }
</style>
