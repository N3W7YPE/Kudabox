-- +goose Up
-- Demo users and facilities only. No containers are seeded; the registry starts empty.

INSERT INTO users (username, password_hash, role) VALUES
    ('dispatcher', '$2a$10$lEkZjL0al.OSNG3oZXAC2OzjT/0VwVy.ZSszX37/.ZmCipobcxRu6', 'dispatcher'),
    ('lease_mgr', '$2a$10$Qd3F7xck.59nUcRKH8BPjOUAM.W4pccENOFAd1EXTnazMNlTVmUQK', 'lease_manager'),
    ('terminal', '$2a$10$KftpImycwumTRjqBfI5LAueiKpaHnmBfc5Wwy9ECkzeRYY/4ZhVJ2', 'terminal_worker'),
    ('accountant', '$2a$10$0R.43oNDOwQtVYPvOEsBvOvL2YIHdBtd1xSdjOSVrvuxAFy.D53pS', 'accountant')
ON CONFLICT (username) DO NOTHING;

INSERT INTO facilities (name_normalized, name_display, type, is_operator_site, unlocode, facility_code) VALUES
    ('terminal-severny', 'Терминал Северный', 'terminal', TRUE, NULL, NULL),
    ('terminal-yuzhny', 'Терминал Южный', 'terminal', TRUE, NULL, NULL),
    ('depo-vostochnoe', 'Депо Восточное', 'depo', TRUE, NULL, NULL),
    ('contractor-severny', 'Ремонтный подрядчик Северный', 'contractor', FALSE, NULL, NULL)
ON CONFLICT (name_normalized) DO NOTHING;

-- +goose Down

DELETE FROM facilities
WHERE name_normalized IN (
    'terminal-severny', 'terminal-yuzhny', 'depo-vostochnoe', 'contractor-severny'
);
DELETE FROM users
WHERE username IN ('dispatcher', 'lease_mgr', 'terminal', 'accountant');
