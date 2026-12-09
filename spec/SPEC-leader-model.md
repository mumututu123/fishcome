# Spec: 鱼来“弱智吧+热梗”小模型本地微调与自动调优 — V1

## Assumptions（前置假设）

1. **V1 聚焦模型训练与调优**：只覆盖“D 盘环境搭建 → 第 0 版 LoRA 基线训练 → 轻量 RSI（`autoresearch` 风格）自动调优循环 → 冠军版与基座对比验收”；GGUF 导出、低配 CPU 机测速与鱼来聊天室联机接入留作 V2。
2. **本机单卡训练**：当前主机为 Windows 11、RTX 5080（16GB VRAM，`sm_120`）、Ryzen 7 9800X3D、32GB RAM、Python 3.12.8、`uv 0.9.8`、`torch 2.9.1+cu128`。
3. **严守 D 盘隔离**：C 盘仅剩 28.3 GB，所有缓存（`HF_HOME`、`MODELSCOPE_CACHE`、`UV_CACHE_DIR`、`PIP_CACHE_DIR`、`TMP`）、虚拟环境、基座模型和 checkpoint 全部放 D 盘 `trainer/` 目录。
4. **关闭思考模式、短回复**：训练与推理统一走非思考路径，回复中位 ~20 字、无 `<think>` 输出。

---

## Objective

基于已精筛终审通过的弱智吧 + 热梗短对话数据集（`train.jsonl` 2,070 条 + `val.jsonl` 120 条，跨集泄漏 0），在本机 RTX 5080 上微调出小尺寸中文幽默对话模型：
- 风格自然呈现弱智吧冷幽默（逻辑反转、一本正经胡说八道、谐音/地狱笑话/段子）与互联网热梗短回复；
- 消除 AI 客服腔与长篇说教，不复读、不乱码；
- 先跑通第 0 版基线，再通过轻量 `autoresearch` 自动调优闭环（受控单变量实验 + 硬规则 + 匿名盲评裁判 + 棘轮保留/回滚）自动寻优，产出明显优于基座的冠军 LoRA Adapter。

---

## Tech Stack

- **基座模型**：首选 **`Qwen/Qwen3.5-4B`**（显式冻结视觉塔、关闭思考模式）；先跑 10 步冒烟测试确认 Windows 原生速度与显存，若因混合架构（Gated DeltaNet）回退过慢，自动切换纯文本 **`Qwen/Qwen3-4B`**。
- **训练框架**：`LLaMA-Factory`（独立 `uv` 虚拟环境 `trainer\.venv`，固定 `torch==2.9.1+cu128` 防止覆盖，国内走 `USE_MODELSCOPE_HUB=1`）。
- **已就绪语料**：
  - `trainer/data/train.jsonl`：2,070 条（弱智吧精选 + 热梗短对话精选，ShareGPT 格式，高频口头禅已封顶，罕见 3-gram 去重完毕）
  - `trainer/data/val.jsonl`：120 条（独立验证集，已验证跨集罕见 3-gram 泄漏 = 0）
  - `trainer/data/dataset_info.json`：已注册 `fishcome_ruozhiba_train` 与 `fishcome_ruozhiba_val`
- **第 0 版基线 LoRA 配置**：
  - `bf16: true`、`gradient_checkpointing: true`、`flash_attn: sdpa`（注意：LLaMA-Factory 中 `disabled` 对应慢速 `eager`，必须显式写 `sdpa`）
  - `template: qwen3_5`（切 `Qwen3-4B` 时换 `qwen3`）、`enable_thinking: false`
  - `lora_rank: 16`、`lora_alpha: 32`（调 `rank` 时联动 `alpha = 2 * rank`）、`lora_dropout: 0.05`、`lora_target: all`
  - `freeze_vision_tower: true`、`freeze_multi_modal_projector: true`（Qwen3.5）
  - `learning_rate: 5e-5`、`warmup_steps: 8`、`lr_scheduler_type: cosine`、`num_train_epochs: 2`（共 260 步）、`eval_strategy: steps`、`eval_steps: 50`、`cutoff_len: 512`
  - `per_device_train_batch_size: 2`、`gradient_accumulation_steps: 8`（等效 batch=16；若冒烟显存吃紧则退回 `1 × 16`）

---

## Lightweight RSI / Autoresearch Loop（基线跑通后启用）

参考 Karpathy `autoresearch` 单卡循环，针对“幽默风格不可只看 `val_loss`”的痛点做双层裁判设计：

1. **两阶段解耦 + 实验账本**：维护 `trainer/rsi/program.md` 与 `trainer/rsi/experiments.tsv`。
   - **阶段 A（训练 RSI）**：固定解码参数（统一温度、逐题固定 seed、`max_new_tokens=128`），每轮从裸基座起只改 1 个训练变量（`learning_rate`、`lora_rank` 联动 `alpha=2*rank`、`num_train_epochs`、`lora_dropout`；若调配比仅从 `train.jsonl` 内部重采，绝不回采含验证集的源表）。磁盘只留第 0 版、冠军和当前候选。
   - **阶段 B（推理采样微调）**：冠军权重定型后，**不重训**，直接扫 3～4 组 `(temperature, repetition_penalty)`。
2. **双集隔离 + 双层裁判（防过拟合与偏差）**：
   - **开发集 vs 终审集分离**：RSI 循环只用从 `val.jsonl` 抽的固定 `dev_30.jsonl` 选优；另备 `holdout_30.jsonl` 彻底封存，仅在全部 RSI 结束后一次性终审“裸基座 vs 第 0 版 vs 最终冠军”。
   - **硬门槛（自动脚本）**：AI 客服腔命中 = 0、新增生成 token 无 `<think>` 泄漏（不扫输入前缀的空思考块）、空回复 = 0、跨题完全相同回复 ≤ 1 次、字符 4-gram 句内复读率 ≤ 5%、平均字数 8～45 字、`val_loss <= baseline + 0.15`。
   - **盲评裁判（AB + BA 双向交换）**：每题正反顺序各评一次，**两次一致才记胜负，翻盘一律记平局**；裁判规则写明“解释笑点判负、字多不加分”。
3. **机算棘轮（Keep / Discard）**：硬门槛全过，且 `wins - losses >= 5` 且有效胜率 `wins / (wins + losses) >= 0.60` → 晋升新冠军；否则丢弃并记账。最多跑 5～8 轮或连续 3 轮无提升即收敛停止。

---

## Commands

```powershell
# 0. 载入 D 盘隔离环境变量
. .\trainer\scripts\env.ps1

# 1. 创建独立训练环境并校验 RTX 5080 (sm_120) 前向+反向
uv venv trainer\.venv --python 3.12 --seed
uv pip install --python trainer\.venv\Scripts\python.exe torch==2.9.1 torchvision==0.24.1 torchaudio==2.9.1 --index-url https://download.pytorch.org/whl/cu128
git clone --depth 1 https://github.com/hiyouga/LLaMA-Factory.git trainer\tools\LLaMA-Factory
uv pip install --python trainer\.venv\Scripts\python.exe --no-deps -e trainer\tools\LLaMA-Factory
uv pip install --python trainer\.venv\Scripts\python.exe -r trainer\configs\requirements-train.txt
trainer\.venv\Scripts\python.exe trainer\scripts\check_env.py

# 2. 下载基座模型到 D 盘本地目录
trainer\.venv\Scripts\python.exe trainer\scripts\download_base.py --model Qwen/Qwen3.5-4B --dest trainer\models\base

# 3. 10 步冒烟测试（验证模板、显存峰值与 Windows 实际耗时）
trainer\.venv\Scripts\llamafactory-cli.exe train trainer\configs\sft_smoke.yaml

# 4. 第 0 版基线 LoRA 训练
trainer\.venv\Scripts\llamafactory-cli.exe train trainer\configs\sft_baseline.yaml

# 5. 生成匿名双盲对照样本（单基座切换 LoRA 防 16G 爆显存，--cand-a base 表示裸基座）
trainer\.venv\Scripts\python.exe trainer\scripts\generate_blind_eval.py --base trainer\models\base --cand-a base --cand-b trainer\saves\baseline --suite trainer\eval\dev_30.jsonl --out trainer\rsi\last_blind.json
```

---

## Project Structure

```text
d:\Code\fishcome\
├── .gitignore
├── spec\SPEC-leader-model.md
└── trainer\
    ├── configs\          # requirements-train.txt / sft_smoke.yaml / sft_baseline.yaml
    ├── data\             # train.jsonl (2070) / val.jsonl (120) / dataset_info.json
    ├── eval\             # blind_30.jsonl (30 题独立盲测集)
    ├── rsi\              # program.md / experiments.tsv / last_blind.json
    ├── scripts\          # env.ps1 / check_env.py / download_base.py / generate_blind_eval.py
    └── tools\ / models\ / .cache\ / .venv\ / saves\   # 全部 gitignored
```

---

## Testing Strategy & Success Criteria

1. **冒烟过关**：10 步冒烟测试无 OOM、无 `<think>` 泄漏、速度可接受（若 Qwen3.5 在 Windows 慢于预期则按预案切 Qwen3-4B）。
2. **第 0 版基线达标**：2,070 条训练完成，`val_loss` 正常下降，30 题盲测中微调版在弱智吧冷幽默感上明显优于未微调基座 + 同提示词。
3. **RSI 自动调优产出**：完成 3～8 轮受控实验并输出 `experiments.tsv` 账本，冠军版硬指标全过（AI 腔 = 0、复读率 ≤ 5%、长度 8～45 字）且盲评稳定胜过第 0 版基线。

---

## Boundaries

- **Always**：每次运行前载入 `trainer\scripts\env.ps1`，确保 C 盘零新增大模型文件/缓存；每轮 RSI 仅改 1 个变量并记账。
- **Ask first**：修改鱼来本体游戏代码、调用付费外部 API、或将实验轮数扩大到超长过夜跑。
- **Never**：不往 C 盘下模型；不把权重/缓存/虚拟环境提交到 Git；绝不用 `blind_30.jsonl` 参与训练。

---

## Out of Scope (Deferred — V2)

- GGUF 转换、量化、Ollama / `llama-server` 离线包打包与低配 CPU 机测速。
- SimPO / DPO 二阶段偏好对齐。
- 鱼来聊天室前端与 WebRTC 联机接入。
