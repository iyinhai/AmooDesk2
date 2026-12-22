# 部署自己的远程入口

已拿到专属配置的设备无需重复注册。这里的操作由维护中转的人执行。公开安装包不包含共享的服务、模型或管理员凭证。

## 1. 准备 PostgreSQL 和 Parse 服务

使用独立的 Parse 应用及 PostgreSQL。需要支持设备账号注册、会话、Schema 管理、按账号设置类级权限以及按对象 ID 的 GET 和局部 PUT。限制其他类的访问权限，尤其不要给新注册用户授予业务表权限。给设备身份设置会话有效期和吊销流程。只把 HTTPS 接口开放给客户端。对单独的手机网页来源配置 CORS，允许 GET、PUT、OPTIONS 与 Content-Type、X-Parse-Application-Id、X-Parse-Session-Token。勿在请求日志中记录认证头或完整请求体。

## 2. 部署手机网页

以下使用保留域名举例，部署时替换为自己管理的域名。根域名填写 `example.org` 时，手机页放在 `https://app.example.org/desk/`，API 使用 `https://api.example.org/parse`。不要与不受信任的网页共用手机页的来源。

```sh
RELAY_DOMAIN=example.org bash remote-site/build.sh
```

只发布 `dist/remote/` 中的 6 个静态文件。请检查实际域名、HTTPS、CORS、缓存和移动端页面，禁止注入第三方脚本。没有设置 RELAY_DOMAIN 时使用仅供离线测试的保留域名。

## 3. 在可信环境注册电脑

在管理员主目录下创建 `~/.amoodesk-operator.json`，限制为仅当前用户可读写。以下为占位示例。

```json
{
  "serverURL": "https://api.example.org/parse",
  "site": "https://app.example.org/desk/",
  "appId": "YOUR_PARSE_APP_ID",
  "masterKey": "YOUR_PARSE_MASTER_KEY"
}
```

执行 `node tools/provision.mjs`。使用 Node.js 22，在创建设备身份及独立表之后，脚本会核对类权限、拒绝匿名读取、验证本机读写，并用 0600 权限写入 `~/Amoo Desk 2/.service.json`。它拒绝覆盖已有配置。管理员配置仅供本地注册，需妥善保管，不能放到项目目录、发布包、网页或发给手机。

每台 Mac 都要单独注册。若在受信任的管理机上为另一台 Mac 生成配置，请使用独立用户目录，将新生成的设备配置安全传给目标 Mac。不要把现有电脑的设备配置或配对文件复制过去。打开或重新启动应用，在「远程派单」完成扫码。

## 4. 数据生命周期

每台 Mac 使用独立的 `AmooDesk2Inbox_<随机后缀>` 类。设备身份只能按 ID 读取或更新本类的一条记录。禁止列表查询、计数、新增、删除和扩展字段。管理端维护每台电脑的设备会话。设备会话到期或泄露时，撤销旧会话并重新注册设备、重新配对。手机解除配对只停止该配对密钥继续生效，无法替代服务端会话吊销。

| 字段 | 内容 |
| --- | --- |
| link | 随机配对编号 |
| hello | 一次性配对握手密文 |
| screen | 设备名、权限、可用工具和心跳的密文 |
| order | 未领取任务批次的密文 |
| answer | 最近任务状态和文字结果的密文 |

24 小时是任务领取期限。数据库中最后一批密文可能保留到下一次覆盖或联网撤销。维护者应另行设置闲置设备、备份和日志的保留期限。电脑上保留的文件和任务记录需在本机管理。
