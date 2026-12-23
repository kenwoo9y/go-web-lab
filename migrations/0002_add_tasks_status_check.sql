-- tasks.status に入れられる値を 'todo' / 'doing' / 'done' の3つに制限する。
--
-- CHECK 制約は、行を INSERT / UPDATE するときに条件を調べ、満たさなければエラーにする。
-- 制約に名前（tasks_status_check）を付けておくと、違反したときのエラーにその名前が出る。
ALTER TABLE tasks
  ADD CONSTRAINT tasks_status_check CHECK (status IN ('todo', 'doing', 'done'));
