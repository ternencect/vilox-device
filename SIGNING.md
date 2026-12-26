# 本机签名

Android 使用系统 JDK 和 Android SDK Build Tools，首次准备时创建本机身份。原地升级沿用 `~/.vilox/android/identity`。
iOS 模拟器使用包内的模拟器 Runner。真机需在 Xcode 中完成配对、开启开发者模式，选择已授权这台设备的开发证书与精确 App ID 描述文件。
鸿蒙真机使用包含本机设备标识和 `dev.vilox.mobile` 的调试 profile。只填写使用平台对应的配置段。

手动配置写在 `~/.vilox/device-signing.json`（权限 0600）。Studio 导入的鸿蒙执行器配置单独保存，优先用于执行器：

```json
{
  "ios": {
    "identity": "Apple Development: Your Name (TEAMID)",
    "profile": "/absolute/path/to/Vilox_Automation.mobileprovision"
  },
  "harmony": {
    "storeFile": "~/.ohos/config/your-app.p12",
    "storePassword": "密钥库密码或 DevEco 加密值",
    "keyAlias": "debugKey",
    "keyPassword": "密钥密码或 DevEco 加密值",
    "certPath": "~/.ohos/config/your-app.cer",
    "profiles": { "dev.vilox.mobile": "~/.ohos/config/your-app.p7b" },
    "signAlg": "SHA256withECDSA",
    "materialDir": "~/.ohos/config/material"
  }
}
```

请将签名文件保存在本机。重签发生在准备目录的副本上。
