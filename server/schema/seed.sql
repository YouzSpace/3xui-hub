-- ControlHub 初始管理员（占位口令 admin123；安装器会用随机口令覆写并标记必须改密）。
-- must_change_password=1：登录后除「设置/改密/退出」外的管理接口一律拒绝，
-- 避免默认口令被遗忘在公网实例上。
INSERT INTO admins (username, password, google2fa_enabled, must_change_password, created_at, updated_at)
VALUES ('admin', '$2y$12$SpzsSTwyRz4OdI6afZLnS.yfrlG55y4PFJyQG5WbYbizjXQKJTnqO', 0, 1, NOW(), NOW())
ON DUPLICATE KEY UPDATE username = username;
