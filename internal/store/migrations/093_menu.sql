-- The side menu as each user arranged it: order of blocks, hidden pages, favourites.
ALTER TABLE users ADD COLUMN menu TEXT NOT NULL DEFAULT '';
