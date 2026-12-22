# 按机器接入 GPU

仅在用户要求配置时执行。先运行 `~/.local/bin/duet doctor`，核实目标主机、项目根目录、服务器驱动、卡号与用户授权。Mac 无本地 NVIDIA 时保持禁用。不要自动把项目发往其他主机。

在目标机备份 `~/.local/share/duet/host.json`，只修改 gpu 字段。projects 为各项目的共同父目录，runner 为宿主机已验证的隔离测试程序，allow 按项目子目录列出获授权卡号。示例如下。

```json
{"gpu":{"projects":"/srv/projects","runner":"/opt/tools/project-test","allow":{"example":[2,3]},"python":{"example":"/opt/envs/example/bin/python"}}}
```

runner 接收 `gpu:<设备次编号列表> --worker-readonly <输出目录> <父目录inode> <Python参数...>`。Duet 按项目传入 DUET_PROJECT_PYTHON 和 DUET_PYTHON_LAUNCHER。宿主验证授权，在隔离环境内设置 CUDA_VISIBLE_DEVICES 和 DUET_TEST_DIR，保留解释器路径，调用 `"$DUET_PYTHON_LAUNCHER" "$@"`，此时位置参数只含 Python 参数。旧 runner 如写死解释器须先适配。必须验证输出路径、卡号映射、项目只读、无网络及隔离条件。缺少合格的 runner 时保持禁用，不用普通 shell 代替。当前协议适用于 Linux NVIDIA，物理卡号 0 至 3。配置后在空闲时重新加载服务，检查工具参数和拒绝越权行为。实卡测试需单独授权，未实测不得宣称可用。
