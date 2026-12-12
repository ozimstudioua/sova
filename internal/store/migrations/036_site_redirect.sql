-- Site mode "redirect": the whole site sends visitors to one address.
ALTER TABLE sites ADD COLUMN redirect_url TEXT NOT NULL DEFAULT '';
