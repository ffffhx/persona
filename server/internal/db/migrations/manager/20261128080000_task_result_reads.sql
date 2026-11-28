-- A manager database is a single owner domain. The source key names the
-- original publication; a delivery channel, re-fetch or read never replaces it.
CREATE TABLE task_results (
    todo_id text NOT NULL REFERENCES todos(id) ON DELETE CASCADE,
    id uuid NOT NULL DEFAULT gen_random_uuid(),
    epoch timestamptz NOT NULL,
    source text NOT NULL,
    machine_id text NOT NULL DEFAULT '',
    session_id text NOT NULL DEFAULT '',
    item_id text NOT NULL DEFAULT '',
    body text NOT NULL,
    ask_round text NOT NULL DEFAULT '',
    published_at timestamptz NOT NULL,
    legacy boolean NOT NULL DEFAULT false,
    PRIMARY KEY(todo_id, id),
    UNIQUE(todo_id, epoch, source)
);
CREATE TABLE task_result_reads (
    todo_id text NOT NULL,
    result_id uuid NOT NULL,
    read_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY(todo_id, result_id),
    FOREIGN KEY(todo_id, result_id) REFERENCES task_results(todo_id,id) ON DELETE CASCADE
);

-- A close and its readable conclusion commit together. Edits and manual
-- closes do not publish. Reopening changes the epoch, retaining the old IDs.
CREATE FUNCTION task_result_close() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.done_at IS NOT NULL AND NEW.done_by IN ('auto','review')
       AND NEW.start_error = '' THEN
        INSERT INTO task_results(todo_id, epoch, source, body, published_at, legacy)
        VALUES (NEW.id, coalesce(NEW.reopened_at, NEW.created_at), 'close',
                coalesce(NEW.done_reason,''), NEW.done_at, trim(coalesce(NEW.done_reason,''))='')
        ON CONFLICT (todo_id, epoch, source) DO NOTHING;
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER task_result_on_close AFTER INSERT OR UPDATE OF done_at,done_by ON todos
    FOR EACH ROW EXECUTE FUNCTION task_result_close();

INSERT INTO task_results(todo_id, epoch, source, body, published_at, legacy)
SELECT id, coalesce(reopened_at,created_at), 'close', coalesce(done_reason,''), done_at, true
FROM todos WHERE done_at IS NOT NULL AND done_by IN ('auto','review') AND start_error = '';

-- reportConcern commits one decision for each formal report, even after the first closes the task.
CREATE FUNCTION task_result_report() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO task_results(todo_id,epoch,source,machine_id,session_id,body,published_at)
    SELECT id,coalesce(reopened_at,created_at),'report:' || NEW.id,NEW.source_machine,NEW.source_session,NEW.choice,NEW.created_at
    FROM todos WHERE id=NEW.todo_id AND kind='concern' AND NEW.created_at>=coalesce(reopened_at,created_at)
    ON CONFLICT(todo_id,epoch,source) DO NOTHING;
    RETURN NEW;
END $$;
CREATE TRIGGER task_result_on_report AFTER INSERT ON todo_decisions FOR EACH ROW
    WHEN (NEW.source='reported') EXECUTE FUNCTION task_result_report();
INSERT INTO task_results(todo_id,epoch,source,machine_id,session_id,body,published_at,legacy)
SELECT t.id,coalesce(t.reopened_at,t.created_at),'report:' || d.id,d.source_machine,d.source_session,d.choice,d.created_at,true
FROM todo_decisions d JOIN todos t ON t.id=d.todo_id
WHERE t.kind='concern' AND d.source='reported' AND d.created_at>=coalesce(t.reopened_at,t.created_at);

-- Older done receipts still identify their own delivery, never what the owner read.
INSERT INTO task_results(todo_id,epoch,source,machine_id,session_id,body,published_at,legacy)
SELECT t.id, coalesce(t.reopened_at,t.created_at), f.id, coalesce(f.body->>'machine_id',''),
       coalesce(f.body->>'session_id',''), f.body->>'summary', f.at, true
FROM assistant_feed f JOIN todos t ON t.id=f.ref
WHERE f.kind='receipt' AND f.body->>'state'='done' AND coalesce(f.body->>'summary','')<>''
  AND f.at >= coalesce(t.reopened_at,t.created_at);

-- The original settings are replayable publications. A reminder changes
-- neither asked_at nor work_since. Capture changes in their writer's transaction.
CREATE FUNCTION task_result_setting(setting_name text, previous jsonb, incoming jsonb, historical boolean)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    entry record;
    event record;
BEGIN
    FOR entry IN SELECT key, value FROM jsonb_each(incoming)
                 WHERE previous->key IS DISTINCT FROM value LOOP
        FOR event IN
            SELECT 'ask:' || (entry.value->>'asked_at') AS source,
                   (entry.value->>'asked_at')::timestamptz AS at,
                   entry.value->>'reason' AS body
             WHERE setting_name='assistant.acceptance' AND entry.value->>'outcome'='done'
            UNION ALL
            SELECT 'check:' || coalesce(entry.value#>>'{check,work_since}',entry.value#>>'{check,at}'),
                   (entry.value#>>'{check,at}')::timestamptz,entry.value#>>'{check,reason}'
             WHERE setting_name='assistant.todo_stages' AND entry.value#>>'{check,verdict}'='done'
            UNION ALL
            SELECT 'live:' || (entry.value#>>'{delivery,at}'), (entry.value#>>'{delivery,at}')::timestamptz,
                   coalesce(nullif(entry.value#>>'{delivery,gate}',''),entry.value->>'pr')
             WHERE setting_name='assistant.todo_stages' AND entry.value#>>'{delivery,state}'='live'
               AND previous#>>ARRAY[entry.key,'delivery','at'] IS DISTINCT FROM entry.value#>>'{delivery,at}'
        LOOP
            IF setting_name='assistant.acceptance' THEN
                -- Only the identical close conclusion may share this exact ask round.
                UPDATE task_results r SET ask_round=entry.value->>'asked_at'
                FROM todos t WHERE t.id=entry.key AND r.todo_id=t.id AND r.epoch=coalesce(t.reopened_at,t.created_at)
                  AND event.at>=r.epoch AND t.done_by='review' AND r.source='close' AND r.body=event.body
                  AND r.body<>'' AND r.ask_round IN ('',entry.value->>'asked_at')
                  AND NOT EXISTS (SELECT FROM task_results a WHERE a.todo_id=t.id AND a.epoch=r.epoch AND a.source=event.source);
                IF FOUND THEN CONTINUE; END IF;
            END IF;
            INSERT INTO task_results(todo_id,epoch,source,body,published_at,legacy,ask_round)
            SELECT id,coalesce(reopened_at,created_at),event.source,
                   coalesce(event.body,''),event.at,historical OR trim(coalesce(event.body,''))='',
                   CASE WHEN setting_name='assistant.acceptance' THEN entry.value->>'asked_at' ELSE '' END
            FROM todos WHERE id=entry.key AND event.at >= coalesce(reopened_at,created_at)
            ON CONFLICT(todo_id,epoch,source) DO NOTHING;
        END LOOP;
    END LOOP;
END $$;
CREATE FUNCTION task_result_setting_trigger() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM task_result_setting(NEW.key, OLD.value, NEW.value, false);
    RETURN NEW;
END $$;
CREATE TRIGGER task_result_on_setting AFTER INSERT OR UPDATE OF value ON settings
    FOR EACH ROW WHEN (NEW.key IN ('assistant.acceptance','assistant.todo_stages'))
    EXECUTE FUNCTION task_result_setting_trigger();
SELECT task_result_setting(key, NULL, value, true)
FROM settings WHERE key IN ('assistant.acceptance','assistant.todo_stages');

-- A feed item names the native answer when available. An older runtime
-- without an item identity gets its durable feed publication as its source.
CREATE FUNCTION task_result_feed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO task_results(todo_id,epoch,source,machine_id,session_id,body,published_at)
    SELECT id,coalesce(reopened_at,created_at),coalesce(nullif(NEW.body->>'result_source',''),NEW.id),
           coalesce(NEW.body->>'machine_id',''),coalesce(NEW.body->>'session_id',''),
           NEW.body->>'summary',NEW.at
    FROM todos WHERE id=NEW.ref AND NEW.at>=coalesce(reopened_at,created_at)
    ON CONFLICT(todo_id,epoch,source) DO NOTHING;
    RETURN NEW;
END $$;
CREATE TRIGGER task_result_on_feed AFTER INSERT ON assistant_feed FOR EACH ROW
    WHEN (NEW.kind='receipt' AND NEW.body->>'state'='done' AND NEW.body->>'result_source' IS NOT NULL)
    EXECUTE FUNCTION task_result_feed();
