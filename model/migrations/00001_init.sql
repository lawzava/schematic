-- +goose Up
-- Schema of docs/block-catalog-and-model.md section 10, plus the indexes at
-- the end. model_test.go checks the tables against that document.
CREATE TABLE project (
  id TEXT PRIMARY KEY, name TEXT NOT NULL,
  head_revision INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL
);

-- L0 blocks and L1 content share one table; the registry defines kinds.
CREATE TABLE node (
  id TEXT PRIMARY KEY,                 -- ULID
  project_id TEXT NOT NULL REFERENCES project(id),
  parent_id TEXT REFERENCES node(id),  -- NULL for top-level blocks
  kind TEXT NOT NULL, kind_version INTEGER NOT NULL,
  slug TEXT NOT NULL, display_name TEXT NOT NULL,
  intent TEXT NOT NULL DEFAULT '',     -- text on every node (#36)
  config TEXT NOT NULL,                -- JSON, validated by kind schema
  UNIQUE (project_id, parent_id, slug)
);

CREATE TABLE edge (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES project(id),
  from_node TEXT NOT NULL REFERENCES node(id), from_port TEXT NOT NULL,
  to_node TEXT NOT NULL REFERENCES node(id),   to_port TEXT NOT NULL,
  config TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE field_source (
  owner_id TEXT NOT NULL,              -- node or edge id
  path TEXT NOT NULL,                  -- JSON pointer into config
  source TEXT NOT NULL CHECK (source IN ('default','llm','user','agent')),
  op_id INTEGER NOT NULL REFERENCES op(id),
  rationale TEXT,
  replaced TEXT,                       -- previous value, for "reset"
  PRIMARY KEY (owner_id, path)
);

CREATE TABLE override (
  node_id TEXT NOT NULL REFERENCES node(id),
  resource_key TEXT NOT NULL, path TEXT NOT NULL,
  value TEXT NOT NULL, op_id INTEGER NOT NULL REFERENCES op(id),
  PRIMARY KEY (node_id, resource_key, path)
);

CREATE TABLE layout (                  -- presentation only, not hashed
  node_id TEXT PRIMARY KEY REFERENCES node(id),
  x REAL, y REAL, w REAL, h REAL, collapsed INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE op (                      -- append-only audit log
  id INTEGER PRIMARY KEY,
  project_id TEXT NOT NULL, change_id TEXT NOT NULL,
  actor_type TEXT NOT NULL CHECK (actor_type IN ('user','agent','llm','system')),
  actor_id TEXT, session_id TEXT,       -- actor and session timeline (#36)
  type TEXT NOT NULL, payload TEXT NOT NULL,
  base_revision INTEGER NOT NULL, result_revision INTEGER NOT NULL,
  idempotency_key TEXT, created_at TEXT NOT NULL
);

CREATE TABLE note (                    -- a node's notes thread (#36)
  id TEXT PRIMARY KEY,
  node_id TEXT NOT NULL REFERENCES node(id),
  actor_type TEXT NOT NULL CHECK (actor_type IN ('user','agent','llm','system')),
  actor_id TEXT, session_id TEXT,
  body TEXT NOT NULL, created_at TEXT NOT NULL,
  resolved INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE ink (                     -- presentation only, not hashed (#35)
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES project(id),
  strokes TEXT NOT NULL                -- pen stroke data; encoding open
);

CREATE TABLE llm_call (                -- why the LLM chose what it chose
  id INTEGER PRIMARY KEY, change_id TEXT NOT NULL,
  model TEXT NOT NULL, prompt_hash TEXT NOT NULL,
  response TEXT NOT NULL, tokens_in INTEGER, tokens_out INTEGER
);

CREATE TABLE environment (
  project_id TEXT NOT NULL, name TEXT NOT NULL CHECK (name IN ('draft','prod')),
  current_generation INTEGER REFERENCES generation(id),
  PRIMARY KEY (project_id, name)
);

CREATE TABLE env_value (
  project_id TEXT NOT NULL, env TEXT NOT NULL, key TEXT NOT NULL,
  value TEXT, secret_ciphertext BLOB,  -- exactly one is set
  PRIMARY KEY (project_id, env, key)
);

CREATE TABLE generation (
  id INTEGER PRIMARY KEY,
  project_id TEXT NOT NULL, env TEXT NOT NULL, seq INTEGER NOT NULL,
  revision INTEGER NOT NULL, semantic_hash TEXT NOT NULL,
  model TEXT NOT NULL,                 -- canonical JSON snapshot
  stack_version TEXT NOT NULL,
  plan TEXT NOT NULL, status TEXT NOT NULL,
  db_snapshot_ref TEXT, git_commit TEXT,
  created_at TEXT NOT NULL, applied_at TEXT,
  UNIQUE (project_id, env, seq)
);

-- Reconciler cache. Rebuildable from adapter observation, so not truth.
CREATE TABLE observed_resource (
  project_id TEXT NOT NULL, env TEXT NOT NULL, resource_key TEXT NOT NULL,
  spec_hash TEXT, status TEXT, last_seen TEXT,
  PRIMARY KEY (project_id, env, resource_key)
);

-- Indexes beyond section 10.
-- NULL parent_id values are distinct in a UNIQUE constraint, so top-level
-- slugs need their own partial index.
CREATE UNIQUE INDEX node_top_level_slug ON node (project_id, slug) WHERE parent_id IS NULL;
CREATE INDEX node_parent ON node (parent_id);
CREATE INDEX edge_project ON edge (project_id);
CREATE INDEX op_idempotency ON op (project_id, idempotency_key);
CREATE INDEX op_revision ON op (project_id, result_revision);
CREATE INDEX op_change ON op (change_id);
CREATE INDEX note_node ON note (node_id);
CREATE INDEX ink_project ON ink (project_id);

-- +goose Down
DROP TABLE observed_resource;
DROP TABLE generation;
DROP TABLE env_value;
DROP TABLE environment;
DROP TABLE llm_call;
DROP TABLE ink;
DROP TABLE note;
DROP TABLE op;
DROP TABLE layout;
DROP TABLE override;
DROP TABLE field_source;
DROP TABLE edge;
DROP TABLE node;
DROP TABLE project;
