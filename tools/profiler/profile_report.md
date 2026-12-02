# Solana Dataset Structural, Statistical & Lossless-Edge-Case Profile

- **Dataset**: `X:\Temp\Sol\Solana_443666000-443666999.json`
- **Exact File Size**: `1061048593` bytes (1011.89 MiB)
- **Blocks**: `1000` | **Transactions**: `140710` (avg `140.7` tx/block)
- **Byte Reconciliation**: Top-level framing (`2001` B) + Block bytes (`1061046592` B) = `1061048593` B (Token sum match: `true`, Semantic sum match: `true`)
- **Audit Runtime**: `8.772s`

## 1. File Layout & Exact JSON Formatting

### 1.1 Top-Level Framing & Whitespace
- **Top-level structure**: JSON Array (`[` ... `]`)
- **Prefix bytes before block 0**: `"["` (hex `5b`, 1 B)
- **Inter-block separators**:
  - `"\n,"` (hex `0a2c`): `999` occurrences
- **Suffix bytes after last block**: `"\n]"` (hex `0a5d`, 2 B)
- **Unquoted whitespace inside blocks**: `0` bytes (0 means strictly compact single-line JSON per block)

### 1.2 Key Ordering & Duplicate Keys
- **Total JSON objects scanned**: `7373811`
- **Lexicographic (ASCII) key-order violations**: `0`
- **Duplicate keys in any object**: `0`

### 1.3 Number Formatting Audit
- **Total integer tokens**: `8121907` (negative: `0`, overflow uint64: `0`)
- **Total float tokens** (contains `.` or `e`/`E`): `897690`
  - Scientific notation lowercase `e`: `35964` | uppercase `E`: `0` | explicit `e+`: `0` | leading-zero exponent (`e-05`): `0`
  - Trailing `.0`: `15112` | Other trailing fractional `0`: `0` | Negative zero: `0`
  - Exact match with Go `encoding/json` float64 formatter: `873272 / 897690` (`97.2799%`)
  - Exact match with `strconv.FormatFloat(f,'g',-1,64)`: `592276 / 897690` (`65.9778%`)
  - Exact match with `strconv.FormatFloat(f,'f',-1,64)`: `846614 / 897690` (`94.3103%`)
  - Exact match with Python/Ryu `.0`-for-whole: `888384 / 897690` (`98.9633%`)
  - Paths containing float tokens:
    - `block.transactions[].meta.preTokenBalances[].uiTokenAmount.uiAmount`: `349694`
    - `block.transactions[].meta.postTokenBalances[].uiTokenAmount.uiAmount`: `320499`
    - `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount`: `221969`
    - `block.transactions[].transaction.message.instructions[].parsed.info.tokenAmount.uiAmount`: `5510`
    - `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.feeAmount.uiAmount`: `18`
  - Scientific notation samples: `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=1.88e-7`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=1.724e-6`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=1.87e-7`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=9.6e-8`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=2.668e-6`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=9.5e-8`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=5.1e-8`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=1.404e-6`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=5e-8`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=3.68e-6`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=3.679e-6`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=3.3e-8`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=1.224e-6`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=3.2e-8`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=2.9e-8`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=2.67e-7`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=2.9e-8`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=1.05e-7`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=2.09e-7`, `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount=1.04e-7`
  - Go `encoding/json` float mismatch samples:
    - `block.transactions[].meta.postTokenBalances[].uiTokenAmount.uiAmount raw=100.0 goJSON=100`
    - `block.transactions[].transaction.message.instructions[].parsed.info.tokenAmount.uiAmount raw=100.0 goJSON=100`
    - `block.transactions[].meta.postTokenBalances[].uiTokenAmount.uiAmount raw=500.0 goJSON=500`
    - `block.transactions[].transaction.message.instructions[].parsed.info.tokenAmount.uiAmount raw=500.0 goJSON=500`
    - `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount raw=100.0 goJSON=100`
    - `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount raw=15.0 goJSON=15`
    - `block.transactions[].meta.postTokenBalances[].uiTokenAmount.uiAmount raw=388074.0 goJSON=388074`
    - `block.transactions[].meta.postTokenBalances[].uiTokenAmount.uiAmount raw=35.0 goJSON=35`
    - `block.transactions[].meta.preTokenBalances[].uiTokenAmount.uiAmount raw=388107.0 goJSON=388107`
    - `block.transactions[].meta.preTokenBalances[].uiTokenAmount.uiAmount raw=2.0 goJSON=2`
    - `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount raw=1.0 goJSON=1`
    - `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount raw=1.724e-6 goJSON=0.000001724`
    - `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount raw=2.668e-6 goJSON=0.000002668`
    - `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount raw=1.404e-6 goJSON=0.000001404`
    - `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount raw=3.68e-6 goJSON=0.00000368`
    - `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount raw=3.679e-6 goJSON=0.000003679`
    - `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount raw=1.224e-6 goJSON=0.000001224`
    - `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount raw=5.0 goJSON=5`
    - `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount raw=1.156e-6 goJSON=0.000001156`
    - `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount raw=6.322e-6 goJSON=0.000006322`

### 1.4 String Escaping & Character Encoding Audit
- **Strings containing any `\` escape**: `613`
  - `\"`: `230` | `\\`: `0` | `\/`: `0` | `\b`: `0` | `\f`: `0` | `\n`: `1` | `\r`: `0` | `\t`: `0`
  - `\uXXXX` lowercase/digits: `597` | `\uXXXX` uppercase A-F: `0` | HTML escapes (`\u003c/3e/26`): `0`
- **Strings with raw unescaped HTML chars (`<`, `>`, `&`)**: `2`
- **Strings with raw non-ASCII UTF-8 bytes (>=0x80)**: `2` strings (`39` non-ASCII bytes)
- **Paths with escaped strings**:
  - `block.transactions[].transaction.message.instructions[].parsed`: `613`
- **Escape samples**:
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342457636824639`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342457639622620`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342493608003655`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342501876095201`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342512105739628`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342512134802435`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342540060463675`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342562192627916`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342598921775440`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342606174960005`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342606257348996`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342626416367153`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342626431467528`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342626508686452`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342626503942863`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342642113162404`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342642139977415`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342681195779118`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342681149023850`
  - `block.transactions[].transaction.message.instructions[].parsed => \u00131788342694103162561`

## 2. Complete Schema Inventory

Total distinct JSON paths discovered: `227`

| Path | Total | Types (obj/arr/str/int/flt/bool/null) | Nulls | Empty (arr/obj/str) | Key Sets (distinct) |
|---|---:|---|---:|---|---:|
| `block` | 1000 | obj:1000 | 0 | - | 1 |
| `block.blockHeight` | 1000 | int:1000 | 0 | - | 0 |
| `block.blockNumber` | 1000 | int:1000 | 0 | - | 0 |
| `block.blockTime` | 1000 | int:1000 | 0 | - | 0 |
| `block.blockhash` | 1000 | str:1000 | 0 | - | 0 |
| `block.parentSlot` | 1000 | int:1000 | 0 | - | 0 |
| `block.previousBlockhash` | 1000 | str:1000 | 0 | - | 0 |
| `block.transactions` | 1000 | arr:1000 | 0 | - | 0 |
| `block.transactions[]` | 140710 | obj:140710 | 0 | - | 1 |
| `block.transactions[].meta` | 140710 | obj:140710 | 0 | - | 2 |
| `block.transactions[].meta.computeUnitsConsumed` | 140710 | int:140710 | 0 | - | 0 |
| `block.transactions[].meta.costUnits` | 140710 | int:140710 | 0 | - | 0 |
| `block.transactions[].meta.err` | 140710 | null:140710 | 140710 | - | 0 |
| `block.transactions[].meta.fee` | 140710 | int:140710 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions` | 140710 | arr:140710 | 0 | arr:80021 | 0 |
| `block.transactions[].meta.innerInstructions[]` | 122648 | obj:122648 | 0 | - | 1 |
| `block.transactions[].meta.innerInstructions[].index` | 122648 | int:122648 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions` | 122648 | arr:122648 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[]` | 614934 | obj:614934 | 0 | - | 2 |
| `block.transactions[].meta.innerInstructions[].instructions[].accounts` | 155821 | arr:155821 | 0 | arr:1082 | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].accounts[]` | 502227 | str:502227 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].data` | 155821 | str:155821 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed` | 459113 | obj:458988, str:125 | 0 | - | 1 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info` | 458988 | obj:458988 | 0 | - | 38 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.account` | 109654 | str:109654 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.amount` | 25999 | str:25999 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.authority` | 243712 | str:243712 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.authorityType` | 30 | str:30 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.base` | 68 | str:68 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.clockSysvar` | 4 | str:4 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.decimals` | 36 | int:36 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.delegate` | 3645 | str:3645 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.destination` | 253152 | str:253152 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.extensionTypes` | 49207 | arr:49207 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.extensionTypes[]` | 49207 | str:49207 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.feeAmount` | 18 | obj:18 | 0 | - | 1 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.feeAmount.amount` | 18 | str:18 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.feeAmount.decimals` | 18 | int:18 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.feeAmount.uiAmount` | 18 | flt:18 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.feeAmount.uiAmountString` | 18 | str:18 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.freezeAuthority` | 16 | str:16 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.instructions` | 1 | arr:1 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.instructions[]` | 2 | obj:2 | 0 | - | 1 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.instructions[].info` | 2 | obj:2 | 0 | - | 1 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.instructions[].info.amount` | 2 | str:2 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.instructions[].info.authority` | 2 | str:2 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.instructions[].info.destination` | 2 | str:2 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.instructions[].info.source` | 2 | str:2 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.instructions[].type` | 2 | str:2 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.lamports` | 54091 | int:54091 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.metadata` | 41 | str:41 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.metadataAddress` | 27 | str:27 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.mint` | 323764 | str:323764 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.mintAuthority` | 567 | str:567 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.multisigAuthority` | 127 | str:127 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.multisigMintAuthority` | 12 | str:12 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.multisigOwner` | 4 | str:4 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.name` | 27 | str:27 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.newAccount` | 49949 | str:49949 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.newAuthority` | 62 | str:18, null:44 | 44 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.nonceAccount` | 5 | str:5 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.nonceAuthority` | 5 | str:5 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.owner` | 110192 | str:110192 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.recentBlockhashesSysvar` | 5 | str:5 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.rentSysvar` | 15 | str:15 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.seed` | 68 | str:68 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.signers` | 143 | arr:143 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.signers[]` | 143 | str:143 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.source` | 300859 | str:300859 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.sourceAccounts` | 1 | arr:1 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.sourceAccounts[]` | 1 | str:1 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.space` | 50295 | int:50295 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.stakeAccount` | 3 | str:3 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.stakeAuthority` | 1 | str:1 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.stakeHistorySysvar` | 4 | str:4 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.symbol` | 27 | str:27 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.systemProgram` | 900 | str:900 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount` | 221969 | obj:221969 | 0 | - | 1 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.amount` | 221969 | str:221969 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.decimals` | 221969 | int:221969 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmount` | 221969 | flt:221969 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenAmount.uiAmountString` | 221969 | str:221969 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.tokenProgram` | 900 | str:900 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.updateAuthority` | 41 | str:41 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.uri` | 27 | str:27 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.wallet` | 900 | str:900 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.info.withdrawAuthority` | 3 | str:3 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].parsed.type` | 458988 | str:458988 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].program` | 459113 | str:459113 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].programId` | 614934 | str:614934 | 0 | - | 0 |
| `block.transactions[].meta.innerInstructions[].instructions[].stackHeight` | 614934 | int:614934 | 0 | - | 0 |
| `block.transactions[].meta.postBalances` | 140710 | arr:140710 | 0 | - | 0 |
| `block.transactions[].meta.postBalances[]` | 2024855 | int:2024855 | 0 | - | 0 |
| `block.transactions[].meta.postTokenBalances` | 140710 | arr:140710 | 0 | arr:82343 | 0 |
| `block.transactions[].meta.postTokenBalances[]` | 351598 | obj:351598 | 0 | - | 1 |
| `block.transactions[].meta.postTokenBalances[].accountIndex` | 351598 | int:351598 | 0 | - | 0 |
| `block.transactions[].meta.postTokenBalances[].mint` | 351598 | str:351598 | 0 | - | 0 |
| `block.transactions[].meta.postTokenBalances[].owner` | 351598 | str:351598 | 0 | - | 0 |
| `block.transactions[].meta.postTokenBalances[].programId` | 351598 | str:351598 | 0 | - | 0 |
| `block.transactions[].meta.postTokenBalances[].uiTokenAmount` | 351598 | obj:351598 | 0 | - | 1 |
| `block.transactions[].meta.postTokenBalances[].uiTokenAmount.amount` | 351598 | str:351598 | 0 | - | 0 |
| `block.transactions[].meta.postTokenBalances[].uiTokenAmount.decimals` | 351598 | int:351598 | 0 | - | 0 |
| `block.transactions[].meta.postTokenBalances[].uiTokenAmount.uiAmount` | 351598 | flt:320499, null:31099 | 31099 | - | 0 |
| `block.transactions[].meta.postTokenBalances[].uiTokenAmount.uiAmountString` | 351598 | str:351598 | 0 | - | 0 |
| `block.transactions[].meta.preBalances` | 140710 | arr:140710 | 0 | - | 0 |
| `block.transactions[].meta.preBalances[]` | 2024855 | int:2024855 | 0 | - | 0 |
| `block.transactions[].meta.preTokenBalances` | 140710 | arr:140710 | 0 | arr:76775 | 0 |
| `block.transactions[].meta.preTokenBalances[]` | 385535 | obj:385535 | 0 | - | 1 |
| `block.transactions[].meta.preTokenBalances[].accountIndex` | 385535 | int:385535 | 0 | - | 0 |
| `block.transactions[].meta.preTokenBalances[].mint` | 385535 | str:385535 | 0 | - | 0 |
| `block.transactions[].meta.preTokenBalances[].owner` | 385535 | str:385535 | 0 | - | 0 |
| `block.transactions[].meta.preTokenBalances[].programId` | 385535 | str:385535 | 0 | - | 0 |
| `block.transactions[].meta.preTokenBalances[].uiTokenAmount` | 385535 | obj:385535 | 0 | - | 1 |
| `block.transactions[].meta.preTokenBalances[].uiTokenAmount.amount` | 385535 | str:385535 | 0 | - | 0 |
| `block.transactions[].meta.preTokenBalances[].uiTokenAmount.decimals` | 385535 | int:385535 | 0 | - | 0 |
| `block.transactions[].meta.preTokenBalances[].uiTokenAmount.uiAmount` | 385535 | flt:349694, null:35841 | 35841 | - | 0 |
| `block.transactions[].meta.preTokenBalances[].uiTokenAmount.uiAmountString` | 385535 | str:385535 | 0 | - | 0 |
| `block.transactions[].meta.returnData` | 2662 | obj:2662 | 0 | - | 1 |
| `block.transactions[].meta.returnData.data` | 2662 | arr:2662 | 0 | - | 0 |
| `block.transactions[].meta.returnData.data[]` | 5324 | str:5324 | 0 | - | 0 |
| `block.transactions[].meta.returnData.programId` | 2662 | str:2662 | 0 | - | 0 |
| `block.transactions[].meta.rewards` | 140710 | null:140710 | 140710 | - | 0 |
| `block.transactions[].meta.status` | 140710 | obj:140710 | 0 | - | 1 |
| `block.transactions[].meta.status.Ok` | 140710 | null:140710 | 140710 | - | 0 |
| `block.transactions[].transaction` | 140710 | obj:140710 | 0 | - | 1 |
| `block.transactions[].transaction.message` | 140710 | obj:140710 | 0 | - | 2 |
| `block.transactions[].transaction.message.accountKeys` | 140710 | arr:140710 | 0 | - | 0 |
| `block.transactions[].transaction.message.accountKeys[]` | 2024855 | obj:2024855 | 0 | - | 1 |
| `block.transactions[].transaction.message.accountKeys[].pubkey` | 2024855 | str:2024855 | 0 | - | 0 |
| `block.transactions[].transaction.message.accountKeys[].signer` | 2024855 | bool:2024855 | 0 | - | 0 |
| `block.transactions[].transaction.message.accountKeys[].source` | 2024855 | str:2024855 | 0 | - | 0 |
| `block.transactions[].transaction.message.accountKeys[].writable` | 2024855 | bool:2024855 | 0 | - | 0 |
| `block.transactions[].transaction.message.addressTableLookups` | 67709 | arr:67709 | 0 | arr:47620 | 0 |
| `block.transactions[].transaction.message.addressTableLookups[]` | 39435 | obj:39435 | 0 | - | 1 |
| `block.transactions[].transaction.message.addressTableLookups[].accountKey` | 39435 | str:39435 | 0 | - | 0 |
| `block.transactions[].transaction.message.addressTableLookups[].readonlyIndexes` | 39435 | arr:39435 | 0 | arr:5002 | 0 |
| `block.transactions[].transaction.message.addressTableLookups[].readonlyIndexes[]` | 175544 | int:175544 | 0 | - | 0 |
| `block.transactions[].transaction.message.addressTableLookups[].writableIndexes` | 39435 | arr:39435 | 0 | arr:12181 | 0 |
| `block.transactions[].transaction.message.addressTableLookups[].writableIndexes[]` | 127035 | int:127035 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions` | 140710 | arr:140710 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[]` | 670454 | obj:670454 | 0 | - | 2 |
| `block.transactions[].transaction.message.instructions[].accounts` | 378718 | arr:378718 | 0 | arr:233373 | 0 |
| `block.transactions[].transaction.message.instructions[].accounts[]` | 2031411 | str:2031411 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].data` | 378718 | str:378718 | 0 | str:6 | 0 |
| `block.transactions[].transaction.message.instructions[].parsed` | 291736 | obj:287251, str:4485 | 0 | str:37 | 1 |
| `block.transactions[].transaction.message.instructions[].parsed.info` | 287251 | obj:287251 | 0 | - | 45 |
| `block.transactions[].transaction.message.instructions[].parsed.info.account` | 214505 | str:214505 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.additionalBytes` | 1 | int:1 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.amount` | 30973 | str:30973 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.authority` | 36414 | str:36414 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.authorityType` | 54 | str:54 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.authorized` | 14 | obj:14 | 0 | - | 1 |
| `block.transactions[].transaction.message.instructions[].parsed.info.authorized.staker` | 14 | str:14 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.authorized.withdrawer` | 14 | str:14 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.base` | 3514 | str:3514 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.bumpSeed` | 8 | int:8 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.clockSysvar` | 43 | str:43 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.decimals` | 6 | int:6 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.delegate` | 18 | str:18 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.destination` | 141680 | str:141680 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.feeRecipient` | 2 | str:2 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.freezeAuthority` | 159 | str:159 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.lamports` | 57851 | int:57851 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.lockup` | 14 | obj:14 | 0 | - | 1 |
| `block.transactions[].transaction.message.instructions[].parsed.info.lockup.custodian` | 14 | str:14 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.lockup.epoch` | 14 | int:14 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.lockup.unixTimestamp` | 14 | int:14 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.lookupTableAccount` | 71 | str:71 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.lookupTableAuthority` | 71 | str:71 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.metadata` | 10 | str:10 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.metadataAddress` | 5 | str:5 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.mint` | 109458 | str:109458 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.mintAuthority` | 37 | str:37 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.multisigAuthority` | 81 | str:81 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.multisigMintAuthority` | 3 | str:3 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.multisigOwner` | 6 | str:6 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.multisigWithdrawWithheldAuthority` | 2 | str:2 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.name` | 5 | str:5 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.newAccount` | 3656 | str:3656 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.newAddresses` | 53 | arr:53 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.newAddresses[]` | 848 | str:848 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.newAuthority` | 59 | str:37, null:22 | 22 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.nonceAccount` | 7478 | str:7478 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.nonceAuthority` | 7478 | str:7478 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.owner` | 87454 | str:87454 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.payerAccount` | 62 | str:62 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.programAccount` | 1 | str:1 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.programDataAccount` | 1 | str:1 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.recentBlockhashesSysvar` | 7478 | str:7478 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.recentSlot` | 8 | int:8 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.recipient` | 5 | str:5 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.rentSysvar` | 193 | str:193 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.seed` | 3514 | str:3514 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.signers` | 92 | arr:92 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.signers[]` | 147 | str:147 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.source` | 136155 | str:136155 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.sourceAccounts` | 3 | arr:3 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.sourceAccounts[]` | 41 | str:41 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.sourceBase` | 10 | str:10 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.sourceOwner` | 10 | str:10 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.sourceSeed` | 10 | str:10 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.space` | 3656 | int:3656 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.stakeAccount` | 48 | str:48 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.stakeAuthority` | 22 | str:22 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.stakeConfigAccount` | 10 | str:10 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.stakeHistorySysvar` | 40 | str:40 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.symbol` | 5 | str:5 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.systemProgram` | 71112 | str:71112 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.tokenAmount` | 5510 | obj:5510 | 0 | - | 1 |
| `block.transactions[].transaction.message.instructions[].parsed.info.tokenAmount.amount` | 5510 | str:5510 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.tokenAmount.decimals` | 5510 | int:5510 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.tokenAmount.uiAmount` | 5510 | flt:5510 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.tokenAmount.uiAmountString` | 5510 | str:5510 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.tokenProgram` | 71050 | str:71050 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.updateAuthority` | 10 | str:10 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.uri` | 5 | str:5 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.voteAccount` | 10 | str:10 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.wallet` | 71050 | str:71050 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.info.withdrawAuthority` | 21 | str:21 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].parsed.type` | 287251 | str:287251 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].program` | 291736 | str:291736 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].programId` | 670454 | str:670454 | 0 | - | 0 |
| `block.transactions[].transaction.message.instructions[].stackHeight` | 670454 | int:670454 | 0 | - | 0 |
| `block.transactions[].transaction.message.recentBlockhash` | 140710 | str:140710 | 0 | - | 0 |
| `block.transactions[].transaction.signatures` | 140710 | arr:140710 | 0 | - | 0 |
| `block.transactions[].transaction.signatures[]` | 169276 | str:169276 | 0 | - | 0 |
| `block.transactions[].version` | 140710 | str:73001, int:67709 | 0 | - | 0 |

### 2.1 Polymorphic & Key-Set Shapes at Key Object Paths

- `block` (total=1000, null=0):
  - `[blockHeight,blockNumber,blockTime,blockhash,parentSlot,previousBlockhash,transactions]`: `1000` (`100.00%`)
- `block.transactions[]` (total=140710, null=0):
  - `[meta,transaction,version]`: `140710` (`100.00%`)
- `block.transactions[].meta` (total=140710, null=0):
  - `[computeUnitsConsumed,costUnits,err,fee,innerInstructions,postBalances,postTokenBalances,preBalances,preTokenBalances,rewards,status]`: `138048` (`98.11%`)
  - `[computeUnitsConsumed,costUnits,err,fee,innerInstructions,postBalances,postTokenBalances,preBalances,preTokenBalances,returnData,rewards,status]`: `2662` (`1.89%`)
- `block.transactions[].meta.status` (total=140710, null=0):
  - `[Ok]`: `140710` (`100.00%`)
- `block.transactions[].meta.err` (total=140710, null=140710):
- `block.transactions[].meta.returnData` (total=2662, null=0):
  - `[data,programId]`: `2662` (`100.00%`)
- `block.transactions[].meta.loadedAddresses`: **ABSENT (0 occurrences)**
- `block.transactions[].meta.preTokenBalances[]` (total=385535, null=0):
  - `[accountIndex,mint,owner,programId,uiTokenAmount]`: `385535` (`100.00%`)
- `block.transactions[].meta.postTokenBalances[]` (total=351598, null=0):
  - `[accountIndex,mint,owner,programId,uiTokenAmount]`: `351598` (`100.00%`)
- `block.transactions[].meta.preTokenBalances[].uiTokenAmount` (total=385535, null=0):
  - `[amount,decimals,uiAmount,uiAmountString]`: `385535` (`100.00%`)
- `block.transactions[].meta.postTokenBalances[].uiTokenAmount` (total=351598, null=0):
  - `[amount,decimals,uiAmount,uiAmountString]`: `351598` (`100.00%`)
- `block.transactions[].meta.innerInstructions[]` (total=122648, null=0):
  - `[index,instructions]`: `122648` (`100.00%`)
- `block.transactions[].meta.innerInstructions[].instructions[]` (total=614934, null=0):
  - `[parsed,program,programId,stackHeight]`: `459113` (`74.66%`)
  - `[accounts,data,programId,stackHeight]`: `155821` (`25.34%`)
- `block.transactions[].transaction` (total=140710, null=0):
  - `[message,signatures]`: `140710` (`100.00%`)
- `block.transactions[].transaction.message` (total=140710, null=0):
  - `[accountKeys,instructions,recentBlockhash]`: `73001` (`51.88%`)
  - `[accountKeys,addressTableLookups,instructions,recentBlockhash]`: `67709` (`48.12%`)
- `block.transactions[].transaction.message.accountKeys[]` (total=2024855, null=0):
  - `[pubkey,signer,source,writable]`: `2024855` (`100.00%`)
- `block.transactions[].transaction.message.addressTableLookups[]` (total=39435, null=0):
  - `[accountKey,readonlyIndexes,writableIndexes]`: `39435` (`100.00%`)
- `block.transactions[].transaction.message.instructions[]` (total=670454, null=0):
  - `[accounts,data,programId,stackHeight]`: `378718` (`56.49%`)
  - `[parsed,program,programId,stackHeight]`: `291736` (`43.51%`)

### 2.2 Polymorphic Scalar/Union Fields
- **`version` distribution**:
  - `"legacy"`: `73001` (`51.88%`)
  - `0`: `67709` (`48.12%`)
- **`meta.err` distribution** (top 15):
  - `null`: `140710` (`100.0000%`)
- **`meta.status` distribution** (top 15):
  - `{"Ok":null}`: `140710` (`100.0000%`)
- **`meta.status` == deterministic function of `meta.err`**: match=`140710`, mismatch=`0`
- **Presence of optional/stripped fields**:
  - `meta.logMessages`: `0` txs (`0` lines)
  - `block.rewards`: `0` entries
  - `meta.rewards` non-null/non-empty: `0` txs
  - `meta.loadedAddresses` non-null: `0` txs
  - `message.addressTableLookups` entries: `39435`
  - `meta.returnData` non-null: `2662` txs
  - Failed txs (`meta.err != null`): `0` (`0` bytes, `0.0000%`)
  - Vote txs (Vote111...): `0` (`0` bytes, `0.0000%`) | Non-vote txs: `140710` (`1060668002` bytes, `99.96%`)

## 3. Exact Raw JSON Byte Breakdown

### 3.1 Token-Level Syntax vs Payload Breakdown (100.00% Exact)

| Token Category | Bytes | Size | Share of File |
|---|---:|---:|---:|
| Top-level framing (`[`, `,\n`, `\n]`) | 2001 | 1.95 KiB | 0.0002% |
| Object key tokens (`"key":`) | 307782855 | 293.52 MiB | 29.01% |
| Structural punctuation (`{ } [ ] ,`) | 49765964 | 47.46 MiB | 4.69% |
| Unquoted whitespace inside blocks | 0 | 0 B | 0.0000% |
| String value quotes (`"` x 2) | 33914572 | 32.34 MiB | 3.20% |
| **Subtotal: Pure JSON Syntax & Keys Overhead** | **391465392** | **373.33 MiB** | **36.89%** |
| String value contents (raw inner bytes) | 601541342 | 573.67 MiB | 56.69% |
| Number value bytes (ASCII digits/.-/e) | 46952562 | 44.78 MiB | 4.43% |
| Boolean / `null` literal bytes | 21089297 | 20.11 MiB | 1.99% |
| **Subtotal: Raw Value Payloads** | **669583201** | **638.56 MiB** | **63.11%** |
| **TOTAL FILE** | **1061048593** | **1011.89 MiB** | **100.00%** |

### 3.2 Semantic Field / Category Breakdown (100.00% Exact, Sorted by Size)

| Category | Bytes | Size | Share of File | Cumulative |
|---|---:|---:|---:|---:|
| `meta.innerInstructions` | 263881615 | 251.66 MiB | 24.87% | 24.87% |
| `message.instructions` | 249988716 | 238.41 MiB | 23.56% | 48.43% |
| `message.accountKeys` | 228362747 | 217.78 MiB | 21.52% | 69.95% |
| `meta.preTokenBalances` | 116631048 | 111.23 MiB | 10.99% | 80.94% |
| `meta.postTokenBalances` | 107005530 | 102.05 MiB | 10.08% | 91.03% |
| `meta.preBalances` | 18895634 | 18.02 MiB | 1.78% | 92.81% |
| `meta.postBalances` | 18778239 | 17.91 MiB | 1.77% | 94.58% |
| `transaction.signatures` | 17341189 | 16.54 MiB | 1.63% | 96.21% |
| `message.recentBlockhash` | 8996273 | 8.58 MiB | 0.85% | 97.06% |
| `tx container shell (`{}`, commas, `meta`/`transaction`/`message` keys)` | 7668711 | 7.31 MiB | 0.72% | 97.79% |
| `message.addressTableLookups` | 6556894 | 6.25 MiB | 0.62% | 98.40% |
| `meta.computeUnitsConsumed` | 3846011 | 3.67 MiB | 0.36% | 98.77% |
| `meta.status` | 2814200 | 2.68 MiB | 0.27% | 99.03% |
| `meta.costUnits` | 2365692 | 2.26 MiB | 0.22% | 99.25% |
| `tx.version` | 2058817 | 1.96 MiB | 0.19% | 99.45% |
| `meta.rewards` | 1969940 | 1.88 MiB | 0.19% | 99.63% |
| `meta.fee` | 1453081 | 1.39 MiB | 0.14% | 99.77% |
| `meta.err` | 1407100 | 1.34 MiB | 0.13% | 99.90% |
| `meta.returnData` | 646565 | 631.41 KiB | 0.06% | 99.96% |
| `block header & container shell` | 378590 | 369.72 KiB | 0.04% | 100.00% |
| `top-level framing` | 2001 | 1.95 KiB | 0.00% | 100.00% |
| **TOTAL** | **1061048593** | **1011.89 MiB** | **100.00%** | **100.00%** |

### 3.3 Sub-Breakdowns of Major Categories

#### `accountKeys` Internal Split
- Total `accountKeys` field bytes: `228362747` (217.78 MiB, `21.52%` of file)
  - Pubkey string inner bytes: `87652899` (83.59 MiB, `38.38%` of `accountKeys`)
  - Metadata (`signer`, `writable`, `source`, keys, quotes, braces): `136574343` (130.25 MiB, `59.81%` of `accountKeys`)

#### `instructions` vs `innerInstructions` Internal Split
| Scope | Total Count | Raw Count | Parsed Count | Raw Bytes | Parsed Bytes | `accounts` B | `data` B | `programId` B | `program` B | `parsed` B | `stackHeight` B |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| Top-level | 670454 | 378718 | 291736 | 148396658 (141.52 MiB) | 98670244 (94.10 MiB) | 99066638 | 20116472 | 37620813 | 7276566 | 69577333 | 10056810 |
| Inner | 614934 | 155821 | 459113 | 85829024 (81.85 MiB) | 170845754 (162.93 MiB) | 25271220 | 48531860 | 34477010 | 9493917 | 126602091 | 9224010 |

#### `preTokenBalances` + `postTokenBalances` Field Byte Split
- Combined tokenBalances bytes: `223636578` (213.28 MiB, `21.08%` of file)
  - `uiTokenAmount`: `80015861` B (76.31 MiB, `35.78%` of tokenBalances)
  - `programId`: `42016581` B (40.07 MiB, `18.79%` of tokenBalances)
  - `owner`: `39776512` B (37.93 MiB, `17.79%` of tokenBalances)
  - `mint`: `38776475` B (36.98 MiB, `17.34%` of tokenBalances)
  - `uiTokenAmount.uiAmountString`: `22630839` B (21.58 MiB, `10.12%` of tokenBalances)
  - `uiTokenAmount.uiAmount`: `16949651` B (16.16 MiB, `7.58%` of tokenBalances)
  - `uiTokenAmount.amount`: `16109924` B (15.36 MiB, `7.20%` of tokenBalances)
  - `accountIndex`: `11962990` B (11.41 MiB, `5.35%` of tokenBalances)
  - `uiTokenAmount.decimals`: `8845654` B (8.44 MiB, `3.96%` of tokenBalances)

## 4. Redundancy & Compressibility Opportunities

### 4.1 Base58 Identifiers: Uniqueness, Canonical Round-Trip & Frequency Concentration

| Identifier Domain | Total Occurrences | Unique Count | Reuse Ratio | Base58 Canon & Exact Len | Frequency Concentration |
|---|---:|---:|---:|---|---|
| `accountKeys[].pubkey` | 2024855 | 183008 | 11.06x | valid:2024855 canon:2024855 len32:2024855 | Top 10: 26.91%, Top 50: 43.66%, Top 100: 49.90%, Top 500: 67.33%, Top 1000: 74.33%, Top 10000: 87.49% |
| `programId` (top+inner) | 1285388 | 428 | 3003.24x | (see AK union) | Top 10: 91.48%, Top 50: 98.74%, Top 100: 99.64%, Top 500: 100.00%, Top 1000: 100.00%, Top 10000: 100.00% |
| `tokenBalances[].mint` | 737133 | 7527 | 97.93x | - | Top 10: 59.79%, Top 50: 85.42%, Top 100: 93.61%, Top 500: 98.32%, Top 1000: 98.89%, Top 10000: 100.00% |
| `tokenBalances[].owner` | 737133 | 32978 | 22.35x | - | Top 10: 25.71%, Top 50: 50.05%, Top 100: 61.37%, Top 500: 75.74%, Top 1000: 80.12%, Top 10000: 92.31% |
| `recentBlockhash` | 140710 | 3451 | 40.77x | valid:140710 canon:140710 len32:140710 | Top 10: 6.09%, Top 50: 14.82%, Top 100: 22.14%, Top 500: 62.15%, Top 1000: 92.42% |
| `signatures[]` | 169276 | 169276 (dups:0) | 1.00x | valid:169276 canon:169276 len64:169276 | ~100% high-entropy Ed25519 |
| `blockhash`/`previousBlockhash` | 2000 | - | - | valid32:2000/2000 | - |
- **Global union of unique pubkeys** (`accountKeys` ∪ `mint` ∪ `owner` ∪ `programId`): `185033` unique pubkeys (`5.65 MiB` raw 32-byte table!)
- **Per-block unique counts (avg across 1000 blocks)**: `accountKeys` = `862.0` unique/block | `recentBlockhash` = `38.3` unique/block
- **Signatures per tx**: map[1:121376 2:14987 3:819 4:2367 5:993 6:140 7:28]

### 4.2 Intra-Transaction `accountKeys` Index Resolution Rates (HUGE Compression Lever!)

In `jsonParsed`, every instruction repeats full 44-byte Base58 pubkey strings instead of 1-byte indices into `tx.message.accountKeys`.

| Pubkey Reference Site | Total Refs | Present in `tx.accountKeys` | Hit Rate | Misses |
|---|---:|---:|---:|---:|
| Top raw `instructions[].programId` | 378718 | 378718 | 100.0000% | 0 |
| Top raw `instructions[].accounts[]` | 2031411 | 2031411 | 100.0000% | 0 |
| Top parsed `instructions[].programId` | 291736 | 291736 | 100.0000% | 0 |
| Inner raw `instructions[].programId` | 155821 | 155821 | 100.0000% | 0 |
| Inner raw `instructions[].accounts[]` | 502227 | 502227 | 100.0000% | 0 |
| Inner parsed `instructions[].programId` | 459113 | 459113 | 100.0000% | 0 |
| `parsed.info.*` 32B pubkey strings | 2369291 | 2368423 | 99.9634% | 868 |
| `tokenBalances[].mint` | 737133 | 713698 | 96.82% | 23435 |
| `tokenBalances[].owner` | 737133 | 723734 | 98.18% | 13399 |
| `tokenBalances[].programId` | 737133 | 737123 | 100.00% | 10 |

### 4.3 `accountKeys` Metadata & Canonical Ordering
- **Keys per tx**: min=`2`, p50=`7`, mean=`14.4`, p90=`27`, p95=`31`, p99=`53`, max=`64`
- **Transactions with duplicate pubkeys inside `accountKeys`**: `0 / 140710`
- **Canonical 6-tier Solana ordering** (`tx:s+w`, `tx:s+r`, `tx:ns+w`, `tx:ns+r`, `lut:ns+w`, `lut:ns+r`): OK=`138541`, Violations=`2169` (`98.4585%` obey)
  - Violation samples: [prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true) prevTier=3 -> tier=2 (transaction|s=false|w=true)]
- **`source` distribution**: map[lookupTable:302579 transaction:1722276]
- **`(source, signer, writable)` combinations**:
  - `transaction|s=false|w=false`: `893907` (`44.15%`)
  - `transaction|s=false|w=true`: `659093` (`32.55%`)
  - `lookupTable|s=false|w=false`: `175557` (`8.67%`)
  - `transaction|s=true|w=true`: `160406` (`7.92%`)
  - `lookupTable|s=false|w=true`: `127022` (`6.27%`)
  - `transaction|s=true|w=false`: `8870` (`0.44%`)

#### Top 15 `programId`s (Top + Inner Instructions)
1. `TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA`: `426853` (`33.21%`)
2. `ComputeBudget111111111111111111111111111111`: `234424` (`18.24%`)
3. `TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb`: `127191` (`9.90%`)
4. `11111111111111111111111111111111`: `120112` (`9.34%`)
5. `pAMMBay6oceH9fJKBRHGP5D4bD4sWpmSwMn52FMfXEA`: `88509` (`6.89%`)
6. `ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL`: `71950` (`5.60%`)
7. `pfeeUxB6jkeY1Hxd7CsFCAjcbHA9rWtchMGdZ6VojVZ`: `44456` (`3.46%`)
8. `EtrnLzgbS7nMMy5fbD42kXiUzGg8XQzJ972Xtk1cjWih`: `32832` (`2.55%`)
9. `LBUZKhRxPF3XUpBCjp4YzTKgLccjZhTSDM9YuVaPwxo`: `14768` (`1.15%`)
10. `JUP6LkbZbjS1jKKwapdHNy74zcZ3tLUZoi5QNyVTaV4`: `14715` (`1.14%`)
11. `W1LDCARDa67SPBG7TFpQivHnEZXRtxCFP13ysEd1bWR`: `13418` (`1.04%`)
12. `BiSoNHVpsVZW2F7rx2eQ59yQwKxzU5NvBcmKshCSUypi`: `11901` (`0.93%`)
13. `2DNbzPochEcyCcWMbL4d9S3u9QqQEj5bbe6cSZFvKsbh`: `5980` (`0.47%`)
14. `MemoSq4gqABAXKb96qnH8TysNcWxMyWCqXgDLGmfcHr`: `4248` (`0.33%`)
15. `SAGE2HAwep459SNq61LHvjxPk4pLPEJLoMETef7f7EE`: `4003` (`0.31%`)

#### Top 15 `accountKeys[].pubkey`
1. `ComputeBudget111111111111111111111111111111`: `116146` (`5.74%`)
2. `11111111111111111111111111111111`: `74979` (`3.70%`)
3. `TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA`: `62203` (`3.07%`)
4. `ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL`: `49443` (`2.44%`)
5. `So11111111111111111111111111111111111111112`: `49279` (`2.43%`)
6. `pfeeUxB6jkeY1Hxd7CsFCAjcbHA9rWtchMGdZ6VojVZ`: `38999` (`1.93%`)
7. `TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb`: `38654` (`1.91%`)
8. `GS4CU59F31iL7aR2Q8zVS8DRrcRnXX1yjQ66TqNVQnaR`: `38435` (`1.90%`)
9. `pAMMBay6oceH9fJKBRHGP5D4bD4sWpmSwMn52FMfXEA`: `38435` (`1.90%`)
10. `ADyA8hdefvWN2dbGGWFotbzWxrAvLW83WG6QCVXvJKqw`: `38395` (`1.90%`)
11. `5PHirr8joyTMp9JMm6nW7hNDVyEYdkzDqazxPD7RaTjx`: `38383` (`1.90%`)
12. `C2aFPdENg4A2HQsmrd5rTw5TaYBX5Ku887cWjbFKtZpw`: `22645` (`1.12%`)
13. `62qc2CNXwrYqQScmEdiZFFAnJR262PxWEuNQtxfafNgV`: `21501` (`1.06%`)
14. `8N3GDaZ2iwN65oxVatKTLPNooAVUJTbfiVJ1ahyqwjSk`: `20675` (`1.02%`)
15. `A7hAgCzFw14fejgCp387JUJRMNyz4j89JKnhtKU8piqW`: `15763` (`0.78%`)

### 4.4 Raw Instruction `data` Encoding, Lengths & Discriminators

#### Top-Level Raw Instructions
- Raw instruction count: `378718` | Empty `data`: `6` | Valid Base58: `378712` (canonical: `378712`) | Invalid Base58: `0` (valid Base64: `0`)
- Raw ASCII Base58 bytes: `16708010` (15.93 MiB) -> Decoded binary bytes: `12358135` (11.79 MiB) — **saving `4349875` bytes (`26.03%`) from Base58->raw binary alone**
- Decoded length (bytes): min=`0`, p50=`9`, mean=`32.6`, p90=`51`, p95=`97`, p99=`608`, max=`721`
- Top 10 decoded lengths: 5B:157699(41.6%), 9B:78205(20.6%), 24B:23538(6.2%), 25B:22216(5.9%), 40B:14585(3.9%), 43B:9614(2.5%), 65B:9517(2.5%), 10B:7659(2.0%), 8B:5840(1.5%), 51B:4932(1.3%)
- Top 10 8-byte discriminators: `33e685a4017f83ad`:22252(5.9%), `2d9bc83425d6bb8c`:14117(3.7%), `0000000000000000`:13529(3.6%), `66063d1201daebea`:11826(3.1%), `0350c30000000000`:9014(2.4%), `c62e1552b4d9e870`:9013(2.4%), `1a4aec976840b7f9`:5536(1.5%), `0340420f00000000`:5484(1.4%), `03b80b0000000000`:5255(1.4%), `03400d0300000000`:4271(1.1%)

#### Inner Raw Instructions
- Raw instruction count: `155821` | Empty `data`: `0` | Valid Base58: `155821` (canonical: `155821`) | Invalid Base58: `0` (valid Base64: `0`)
- Raw ASCII Base58 bytes: `47129471` (44.95 MiB) -> Decoded binary bytes: `34467426` (32.87 MiB) — **saving `12662045` bytes (`26.87%`) from Base58->raw binary alone**
- Decoded length (bytes): min=`1`, p50=`43`, mean=`221.2`, p90=`488`, p95=`488`, p99=`1231`, max=`1239`
- Top 10 decoded lengths: 34B:49357(31.7%), 425B:22631(14.5%), 473B:11772(7.6%), 488B:9421(6.0%), 145B:4867(3.1%), 163B:4861(3.1%), 128B:3997(2.6%), 24B:3706(2.4%), 25B:3293(2.1%), 18B:2936(1.9%)
- Top 10 8-byte discriminators: `e445a52e51cb9a1d`:65674(42.1%), `e7257e55cf5b3f34`:44452(28.5%), `f70786cbb5479947`:8092(5.2%), `8de6d6f209d1cfaa`:8092(5.2%), `2b04ed0b1ac91e62`:3968(2.5%), `f8c69e91e17587c8`:3772(2.4%), `afd893f54031b1e1`:2734(1.8%), `414b3f4ceb5b5b88`:1768(1.1%), `c9c423ed85b38f1c`:1318(0.8%), `d8e9a45c3addabed`:940(0.6%)

### 4.5 Parsed Instructions (`parsed` / `program` / `type`) Audit

- **`program` <-> `programId` mapping**:
  - `program="spl-token"` -> `TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA` (426853), `TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb` (127191)
  - `program="system"` -> `11111111111111111111111111111111` (120112)
  - `program="spl-associated-token-account"` -> `ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL` (71950)
  - `program="spl-memo"` -> `MemoSq4gqABAXKb96qnH8TysNcWxMyWCqXgDLGmfcHr` (4248), `Memo1UhkJRfHyvLMcVucJwxXeuD728EqVDDwQDxFMNo` (361), `Memo4c2pN8afCj432Lb7RMVKi9PbQnnW7ewFFaV3oAH` (1)
  - `program="address-lookup-table"` -> `AddressLookupTab1e1111111111111111111111111` (71)
  - `program="stake"` -> `Stake11111111111111111111111111111111111111` (61)
  - `program="bpf-upgradeable-loader"` -> `BPFLoaderUpgradeab1e11111111111111111111111` (1)
- **Any `programId` mapped to >1 `program` name?**: **NO (100% deterministic `programId -> program` mapping!)**
- **`spl-memo` string instructions**: count=`4610`, raw bytes=`216870` (211.79 KiB), non-ASCII=`1`
  - Samples: `"roomID:0c1150da549e4fc5aa7ad2ff52649328"`, `"race-tx:jito-b:6a97f011:104"`, `"NY_C-ASTRALANE-S0-ec49431f-443666046"`, `"race-tx:jito-b:6a97f011:110"`, `"74c29d2c9eb676f22c220f96298e5858cea08ba5fc90185df98553ee342609c7"`

#### All 53 Parsed `(program:type)` Shapes by Raw JSON Bytes

| `program:type` | Top Count | Inner Count | Total Bytes | Share of Parsed | Distinct `info` Key-Sets |
|---|---:|---:|---:|---:|---|
| `spl-token:transferChecked` | 5452 | 221942 | 107483993 (102.50 MiB) | 39.88% | `[authority,destination,mint,source,tokenAmount]:227322; [destination,mint,multisigAuthority,signers,source,tokenAmount]:72` |
| `spl-associated-token-account:createIdempotent` | 70784 | 657 | 35512173 (33.87 MiB) | 13.18% | `[account,mint,source,systemProgram,tokenProgram,wallet]:71441` |
| `spl-token:closeAccount` | 80238 | 6782 | 27139410 (25.88 MiB) | 10.07% | `[account,destination,owner]:87010; [account,destination,multisigOwner,signers]:10` |
| `spl-token:initializeAccount3` | 3378 | 49444 | 16372548 (15.61 MiB) | 6.07% | `[account,mint,owner]:52822` |
| `system:createAccount` | 142 | 49883 | 16353089 (15.60 MiB) | 6.07% | `[lamports,newAccount,owner,source,space]:50025` |
| `system:transfer` | 54163 | 4139 | 15004479 (14.31 MiB) | 5.57% | `[destination,lamports,source]:58302` |
| `spl-token:getAccountDataSize` | 0 | 49211 | 11518297 (10.98 MiB) | 4.27% | `[extensionTypes,mint]:49207; [mint]:4` |
| `spl-token:initializeImmutableOwner` | 0 | 49207 | 10232883 (9.76 MiB) | 3.80% | `[account]:49207` |
| `spl-token:burn` | 29144 | 1576 | 9887556 (9.43 MiB) | 3.67% | `[account,amount,authority,mint]:30720` |
| `spl-token:transfer` | 1783 | 20232 | 7292206 (6.95 MiB) | 2.71% | `[amount,authority,destination,source]:21887; [amount,destination,multisigAuthority,signers,source]:128` |
| `spl-token:syncNative` | 30263 | 501 | 5966767 (5.69 MiB) | 2.21% | `[account]:30764` |
| `system:advanceNonce` | 7459 | 0 | 2407070 (2.30 MiB) | 0.89% | `[nonceAccount,nonceAuthority,recentBlockhashesSysvar]:7459` |
| `system:createAccountWithSeed` | 3514 | 66 | 1538861 (1.47 MiB) | 0.57% | `[base,lamports,newAccount,owner,seed,source,space]:3580` |
| `spl-token:approve` | 17 | 3643 | 1170769 (1.12 MiB) | 0.43% | `[amount,delegate,owner,source]:3660` |
| `spl-memo:<string>` | 4485 | 125 | 705530 (688.99 KiB) | 0.26% | `` |
| `spl-associated-token-account:create` | 266 | 243 | 248128 (242.31 KiB) | 0.09% | `[account,mint,source,systemProgram,tokenProgram,wallet]:509` |
| `spl-token:mintTo` | 26 | 513 | 176820 (172.68 KiB) | 0.07% | `[account,amount,mint,mintAuthority]:524; [account,amount,mint,multisigMintAuthority,signers]:15` |
| `system:assign` | 0 | 366 | 84166 (82.19 KiB) | 0.03% | `[account,owner]:366` |
| `system:allocate` | 0 | 344 | 65327 (63.80 KiB) | 0.02% | `[account,space]:344` |
| `spl-token:initializeAccount` | 159 | 10 | 62187 (60.73 KiB) | 0.02% | `[account,mint,owner,rentSysvar]:169` |
| `address-lookup-table:extendLookupTable` | 53 | 0 | 62092 (60.64 KiB) | 0.02% | `[lookupTableAccount,lookupTableAuthority,newAddresses,payerAccount,systemProgram]:53` |
| `spl-token:thawAccount` | 136 | 0 | 42700 (41.70 KiB) | 0.02% | `[account,freezeAuthority,mint]:136` |
| `spl-token:setAuthority` | 54 | 30 | 27578 (26.93 KiB) | 0.01% | `[authority,authorityType,mint,newAuthority]:39; [account,authority,authorityType,newAuthority]:37; [authorityType,mint,multisigAuthority,newAuthority,signers]:8` |
| `spl-token:burnChecked` | 54 | 6 | 23781 (23.22 KiB) | 0.01% | `[account,authority,mint,tokenAmount]:60` |
| `spl-token:initializeTokenMetadata` | 5 | 27 | 17009 (16.61 KiB) | 0.01% | `[metadata,mint,mintAuthority,name,symbol,updateAuthority,uri]:32` |
| `spl-token:unwrapLamports` | 3 | 35 | 12812 (12.51 KiB) | 0.00% | `[amount,authority,destination,source]:38` |
| `spl-token:initializeMint2` | 5 | 36 | 12494 (12.20 KiB) | 0.00% | `[decimals,freezeAuthority,mint,mintAuthority]:21; [decimals,mint,mintAuthority]:20` |
| `stake:withdraw` | 21 | 3 | 11273 (11.01 KiB) | 0.00% | `[clockSysvar,destination,lamports,stakeAccount,stakeHistorySysvar,withdrawAuthority]:24` |
| `spl-token:transferCheckedWithFee` | 0 | 18 | 10002 (9.77 KiB) | 0.00% | `[authority,destination,feeAmount,mint,source,tokenAmount]:18` |
| `spl-token:initializeMetadataPointer` | 5 | 27 | 8959 (8.75 KiB) | 0.00% | `[metadataAddress,mint]:27; [authority,metadataAddress,mint]:5` |
| `system:initializeNonce` | 18 | 5 | 8853 (8.65 KiB) | 0.00% | `[nonceAccount,nonceAuthority,recentBlockhashesSysvar,rentSysvar]:23` |
| `stake:initialize` | 14 | 0 | 6672 (6.52 KiB) | 0.00% | `[authorized,lockup,rentSysvar,stakeAccount]:14` |
| `spl-token:updateTokenMetadataAuthority` | 5 | 14 | 5646 (5.51 KiB) | 0.00% | `[metadata,newAuthority,updateAuthority]:19` |
| `spl-token:freezeAccount` | 17 | 0 | 5371 (5.25 KiB) | 0.00% | `[account,freezeAuthority,mint]:17` |
| `stake:delegate` | 10 | 0 | 5115 (5.00 KiB) | 0.00% | `[clockSysvar,stakeAccount,stakeAuthority,stakeConfigAccount,stakeHistorySysvar,voteAccount]:10` |
| `spl-token:initializeMintCloseAuthority` | 0 | 18 | 4873 (4.76 KiB) | 0.00% | `[mint,newAuthority]:18` |
| `stake:merge` | 9 | 1 | 4355 (4.25 KiB) | 0.00% | `[clockSysvar,destination,source,stakeAuthority,stakeHistorySysvar]:10` |
| `system:transferWithSeed` | 10 | 0 | 4056 (3.96 KiB) | 0.00% | `[destination,lamports,source,sourceBase,sourceOwner,sourceSeed]:10` |
| `address-lookup-table:createLookupTable` | 8 | 0 | 3550 (3.47 KiB) | 0.00% | `[bumpSeed,lookupTableAccount,lookupTableAuthority,payerAccount,recentSlot,systemProgram]:8` |
| `spl-token:harvestWithheldTokensToMint` | 3 | 1 | 2880 (2.81 KiB) | 0.00% | `[mint,sourceAccounts]:4` |
| `spl-token:revoke` | 11 | 0 | 2684 (2.62 KiB) | 0.00% | `[owner,source]:11` |
| `spl-token:mintToChecked` | 3 | 3 | 2455 (2.40 KiB) | 0.00% | `[account,mint,mintAuthority,tokenAmount]:6` |
| `address-lookup-table:closeLookupTable` | 5 | 0 | 1755 (1.71 KiB) | 0.00% | `[lookupTableAccount,lookupTableAuthority,recipient]:5` |
| `address-lookup-table:deactivateLookupTable` | 5 | 0 | 1483 (1.45 KiB) | 0.00% | `[lookupTableAccount,lookupTableAuthority]:5` |
| `stake:deactivate` | 3 | 0 | 956 (956 B) | 0.00% | `[clockSysvar,stakeAccount,stakeAuthority]:3` |
| `spl-token:withdrawWithheldTokensFromMint` | 2 | 0 | 830 (830 B) | 0.00% | `[feeRecipient,mint,multisigWithdrawWithheldAuthority,signers]:2` |
| `system:allocateWithSeed` | 0 | 2 | 646 (646 B) | 0.00% | `[account,base,owner,seed,space]:2` |
| `spl-token:batch` | 0 | 1 | 598 (598 B) | 0.00% | `[instructions]:1` |
| `spl-token:initializePermanentDelegate` | 0 | 2 | 532 (532 B) | 0.00% | `[delegate,mint]:2` |
| `system:withdrawFromNonce` | 1 | 0 | 470 (470 B) | 0.00% | `[destination,lamports,nonceAccount,nonceAuthority,recentBlockhashesSysvar,rentSysvar]:1` |
| `spl-token:approveChecked` | 1 | 0 | 442 (442 B) | 0.00% | `[delegate,mint,owner,source,tokenAmount]:1` |
| `bpf-upgradeable-loader:extendProgram` | 1 | 0 | 422 (422 B) | 0.00% | `[additionalBytes,payerAccount,programAccount,programDataAccount,systemProgram]:1` |
| `spl-token:initializeMint` | 1 | 0 | 395 (395 B) | 0.00% | `[decimals,freezeAuthority,mint,mintAuthority,rentSysvar]:1` |

Total distinct `(program:type)` pairs: `53`

#### `stackHeight` Distributions & `innerInstructions` Indexing
- Top-level instruction `stackHeight`: map[1:670454]
- Inner instruction `stackHeight`: map[2:553721 3:57086 4:4094 5:33]
- `innerInstructions`: empty array txs=`80021` (`56.87%`), non-empty groups=`122648`, strictly increasing `index` txs=`60689`, non-monotone=`0`

### 4.6 Balances, Fees, Compute Units & Token Balance Patterns

#### SOL Balances (`preBalances` / `postBalances`)
- Total balance entries: `2024855` | `len(pre) != len(post)`: `0` | `len(pre) != len(accountKeys)`: `0`
- **Unchanged (`pre == post`)**: `1702612 / 2024855` (`84.09%`) | **Changed**: `322243` (`15.91%`)
- Zero `preBalances`: `148053` (`7.31%`) | Zero `postBalances`: `189804` (`9.37%`) | Max balance: `3587255139344487` lamports
- `preBalances[0] - postBalances[0] == fee`: `80032 / 140710` (`56.88%`)
- Top 10 `fee` values (max=`900005000`, zero=`0`): `5000`:57957(41.2%), `20000`:9852(7.0%), `5001`:7245(5.1%), `10000`:6302(4.5%), `15000`:4086(2.9%), `11500`:2935(2.1%), `5235`:2773(2.0%), `5324`:2327(1.7%), `125000`:2030(1.4%), `9000`:2023(1.4%)
- `computeUnitsConsumed`: count=`140710`, zero=`0`, mean=`54020.0`, max=`1256702`
- `costUnits`: count=`140710`, zero=`0`, mean=`58160.7`, max=`1274159`, `costUnits < CU`: `0`, `costUnits == CU`: `0`
- Top 10 common `preBalances` values (rent-exempt etc.): `1`:191801(9.5%), `0`:148053(7.3%), `2074080`:126382(6.2%), `2039280`:118879(5.9%), `198796820`:62203(3.1%), `3388612899`:49443(2.4%), `1807515117625`:49279(2.4%), `6046721`:38999(1.9%), `70128638`:38654(1.9%), `4641093`:38435(1.9%)
- Top 10 non-zero balance deltas (`post - pre`): `-2074080`:36599(11.4%), `-5000`:27271(8.5%), `-5001`:6827(2.1%), `-10000`:2909(0.9%), `-5235`:2774(0.9%), `+2074080`:2476(0.8%), `-5324`:2328(0.7%), `+50000000`:2130(0.7%), `-125000`:2026(0.6%), `-9000`:2016(0.6%)

#### Token Balances (`preTokenBalances` / `postTokenBalances`)
- `preTokenBalances` entries: `385535` | `postTokenBalances` entries: `351598`
- Matched by `accountIndex` across pre & post: `348215` (`99.04%` of post)
  - Identical `(mint, owner, programId, decimals)` between pre & post: `348215 / 348215` (`100.0000%`)
  - Identical `amount` too (completely unchanged entry!): `63448 / 348215` (`18.22%`)
- Pre-only (closed): `37320` | Post-only (newly created): `3383`
- `tokenBalances[].programId` distribution:
  - `TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA`: `513601` (`69.68%`)
  - `TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb`: `223532` (`30.32%`)

#### Deterministic `uiAmount` & `uiAmountString` Audit (CRITICAL LOSSLESS CHECK!)

**meta.{pre,post}TokenBalances[].uiTokenAmount** (total=`737133`):
- `amount == "0"`: `66940` (`9.08%`) | Non-uint64 `amount`: `0` (samples: [])
- `decimals` distribution: map[0:10284 2:114 3:25 4:1188 5:646 6:473623 7:47 8:5397 9:245751 10:54 11:4]
- **`uiAmountString` deterministic derivation from `(amount, decimals)`**: match=`737133 / 737133` (`100.000000%`), mismatches=`0`
- **`uiAmount` token breakdown**: `null`=`66940`, integer-token=`0`, float-token=`670193`
  - `uiAmount == null` samples: `amt=0 dec=6 uiStr="0"`, `amt=0 dec=6 uiStr="0"`, `amt=0 dec=6 uiStr="0"`, `amt=0 dec=6 uiStr="0"`, `amt=0 dec=6 uiStr="0"`, `amt=0 dec=9 uiStr="0"`, `amt=0 dec=9 uiStr="0"`, `amt=0 dec=6 uiStr="0"`, `amt=0 dec=6 uiStr="0"`, `amt=0 dec=6 uiStr="0"`, `amt=0 dec=6 uiStr="0"`, `amt=0 dec=6 uiStr="0"`, `amt=0 dec=6 uiStr="0"`, `amt=0 dec=6 uiStr="0"`, `amt=0 dec=6 uiStr="0"`, `amt=0 dec=6 uiStr="0"`, `amt=0 dec=6 uiStr="0"`, `amt=0 dec=6 uiStr="0"`, `amt=0 dec=6 uiStr="0"`, `amt=0 dec=6 uiStr="0"`
- **`uiAmount` (non-null, n=`670193`) deterministic derivation tests**:
  - Go `encoding/json` of `parseFloat(uiAmountString)`: `655607 / 670193` (`97.823612%`, mismatches=`14586`)
  - Go `encoding/json` of `float64(amount)/10^decimals`: `657111 / 670193` (`98.048025%`)
  - `strconv.FormatFloat(f,'g',-1,64)`: `429882 / 670193` (`64.143016%`)
  - `strconv.FormatFloat(f,'f',-1,64)`: `654749 / 670193` (`97.695589%`)
  - Python/Ryu (`.0` on whole): `667813 / 670193` (`99.644878%`)
  - Literal `uiAmount == uiAmountString`: `652380 / 670193` (`97.342109%`, mismatches=`17813`)
  - GoJSON mismatch samples:
    - `amt=100000000 dec=6 uiAmt=100.0 goJSON=100 uiStr=100`
    - `amt=500000000 dec=6 uiAmt=500.0 goJSON=500 uiStr=500`
    - `amt=388074 dec=0 uiAmt=388074.0 goJSON=388074 uiStr=388074`
    - `amt=35 dec=0 uiAmt=35.0 goJSON=35 uiStr=35`
    - `amt=388107 dec=0 uiAmt=388107.0 goJSON=388107 uiStr=388107`
    - `amt=2 dec=0 uiAmt=2.0 goJSON=2 uiStr=2`
    - `amt=9261327723597669 dec=6 uiAmt=9261327723.597668 goJSON=9261327723.59767 uiStr=9261327723.597669`
    - `amt=10840853546814409 dec=6 uiAmt=10840853546.814407 goJSON=10840853546.81441 uiStr=10840853546.814409`
    - `amt=10840853546814409 dec=6 uiAmt=10840853546.814407 goJSON=10840853546.81441 uiStr=10840853546.814409`
    - `amt=1000000000 dec=6 uiAmt=1000.0 goJSON=1000 uiStr=1000`
    - `amt=1772000000 dec=6 uiAmt=1772.0 goJSON=1772 uiStr=1772`
    - `amt=1635000000 dec=6 uiAmt=1635.0 goJSON=1635 uiStr=1635`
    - `amt=1000000000 dec=6 uiAmt=1000.0 goJSON=1000 uiStr=1000`
    - `amt=13800252777947359 dec=9 uiAmt=13800252.77794736 goJSON=13800252.777947359 uiStr=13800252.777947359`
    - `amt=42478338542280961 dec=9 uiAmt=42478338.54228096 goJSON=42478338.542280965 uiStr=42478338.542280961`
    - `amt=14100252777947359 dec=9 uiAmt=14100252.77794736 goJSON=14100252.777947359 uiStr=14100252.777947359`
    - `amt=600000000000 dec=9 uiAmt=600.0 goJSON=600 uiStr=600`
    - `amt=42178338542280961 dec=9 uiAmt=42178338.54228096 goJSON=42178338.542280965 uiStr=42178338.542280961`
    - `amt=10826555171254045 dec=6 uiAmt=10826555171.254044 goJSON=10826555171.254045 uiStr=10826555171.254045`
    - `amt=10000000 dec=6 uiAmt=10.0 goJSON=10 uiStr=10`
  - Exact-string mismatch samples (first 10):
    - `amt=100000000 dec=6 uiAmt=100.0 uiStr=100`
    - `amt=500000000 dec=6 uiAmt=500.0 uiStr=500`
    - `amt=388074 dec=0 uiAmt=388074.0 uiStr=388074`
    - `amt=35 dec=0 uiAmt=35.0 uiStr=35`
    - `amt=388107 dec=0 uiAmt=388107.0 uiStr=388107`
    - `amt=2 dec=0 uiAmt=2.0 uiStr=2`
    - `amt=817938031107074409 dec=9 uiAmt=817938031.1070744 uiStr=817938031.107074409`
    - `amt=817946511110361009 dec=9 uiAmt=817946511.110361 uiStr=817946511.110361009`
    - `amt=10829976476500722 dec=6 uiAmt=10829976476.500723 uiStr=10829976476.500722`
    - `amt=12896792680082672 dec=9 uiAmt=12896792.680082671 uiStr=12896792.680082672`

**parsed.info.tokenAmount** (total=`227479`):
- `amount == "0"`: `16` (`0.01%`) | Non-uint64 `amount`: `0` (samples: [])
- `decimals` distribution: map[0:13 3:8 4:184 5:79 6:129167 7:5 8:817 9:97203 10:2 11:1]
- **`uiAmountString` deterministic derivation from `(amount, decimals)`**: match=`227479 / 227479` (`100.000000%`), mismatches=`0`
- **`uiAmount` token breakdown**: `null`=`0`, integer-token=`0`, float-token=`227479`
- **`uiAmount` (non-null, n=`227479`) deterministic derivation tests**:
  - Go `encoding/json` of `parseFloat(uiAmountString)`: `216159 / 227479` (`95.023716%`, mismatches=`11320`)
  - Go `encoding/json` of `float64(amount)/10^decimals`: `216161 / 227479` (`95.024596%`)
  - `strconv.FormatFloat(f,'g',-1,64)`: `162394 / 227479` (`71.388568%`)
  - `strconv.FormatFloat(f,'f',-1,64)`: `190359 / 227479` (`83.682010%`)
  - Python/Ryu (`.0` on whole): `219047 / 227479` (`96.293284%`)
  - Literal `uiAmount == uiAmountString`: `190356 / 227479` (`83.680691%`, mismatches=`37123`)
  - GoJSON mismatch samples:
    - `amt=100000000 dec=6 uiAmt=100.0 goJSON=100 uiStr=100`
    - `amt=500000000 dec=6 uiAmt=500.0 goJSON=500 uiStr=500`
    - `amt=100000000 dec=6 uiAmt=100.0 goJSON=100 uiStr=100`
    - `amt=15000000 dec=6 uiAmt=15.0 goJSON=15 uiStr=15`
    - `amt=1000000 dec=6 uiAmt=1.0 goJSON=1 uiStr=1`
    - `amt=1724 dec=9 uiAmt=1.724e-6 goJSON=0.000001724 uiStr=0.000001724`
    - `amt=2668 dec=9 uiAmt=2.668e-6 goJSON=0.000002668 uiStr=0.000002668`
    - `amt=1404 dec=9 uiAmt=1.404e-6 goJSON=0.000001404 uiStr=0.000001404`
    - `amt=3680 dec=9 uiAmt=3.68e-6 goJSON=0.00000368 uiStr=0.00000368`
    - `amt=3679 dec=9 uiAmt=3.679e-6 goJSON=0.000003679 uiStr=0.000003679`
    - `amt=1224 dec=9 uiAmt=1.224e-6 goJSON=0.000001224 uiStr=0.000001224`
    - `amt=5000000000 dec=9 uiAmt=5.0 goJSON=5 uiStr=5`
    - `amt=1156 dec=9 uiAmt=1.156e-6 goJSON=0.000001156 uiStr=0.000001156`
    - `amt=6322 dec=9 uiAmt=6.322e-6 goJSON=0.000006322 uiStr=0.000006322`
    - `amt=6321 dec=9 uiAmt=6.321e-6 goJSON=0.000006321 uiStr=0.000006321`
    - `amt=1337 dec=9 uiAmt=1.337e-6 goJSON=0.000001337 uiStr=0.000001337`
    - `amt=1336 dec=9 uiAmt=1.336e-6 goJSON=0.000001336 uiStr=0.000001336`
    - `amt=3015 dec=9 uiAmt=3.015e-6 goJSON=0.000003015 uiStr=0.000003015`
    - `amt=2702 dec=9 uiAmt=2.702e-6 goJSON=0.000002702 uiStr=0.000002702`
    - `amt=1488 dec=9 uiAmt=1.488e-6 goJSON=0.000001488 uiStr=0.000001488`
  - Exact-string mismatch samples (first 10):
    - `amt=100000000 dec=6 uiAmt=100.0 uiStr=100`
    - `amt=500000000 dec=6 uiAmt=500.0 uiStr=500`
    - `amt=100000000 dec=6 uiAmt=100.0 uiStr=100`
    - `amt=15000000 dec=6 uiAmt=15.0 uiStr=15`
    - `amt=1000000 dec=6 uiAmt=1.0 uiStr=1`
    - `amt=188 dec=9 uiAmt=1.88e-7 uiStr=0.000000188`
    - `amt=1724 dec=9 uiAmt=1.724e-6 uiStr=0.000001724`
    - `amt=187 dec=9 uiAmt=1.87e-7 uiStr=0.000000187`
    - `amt=96 dec=9 uiAmt=9.6e-8 uiStr=0.000000096`
    - `amt=2668 dec=9 uiAmt=2.668e-6 uiStr=0.000002668`

### 4.7 Block-Level Patterns (`blockNumber`, `parentSlot`, `blockHeight`, `blockTime`, `blockhash`, `recentBlockhash`)

- **`blockNumber` range**: `443666000` .. `443666999` (`1000` blocks; consecutive delta distribution: map[1:999])
- **`blockNumber - parentSlot`** distribution: map[1:1000]
- **`blockHeight` range**: `421713465` .. `421714464` (consecutive delta distribution: map[1:999])
- **`blockTime` range**: `1788342417` .. `1788342732` (span `315`s; consecutive delta distribution: map[0:684 1:315])
- **`previousBlockhash == prev.blockhash`**: match=`999`, mismatch=`0` (`100.00%`)
- **`recentBlockhash` hits in this file's 1000 blockhashes**: `128269 / 140710` tx refs (`91.16%`), `999 / 3451` unique RBHs
- **Block size range**: min=`65.39 KiB`, avg=`1.01 MiB`, max=`5.72 MiB`
- **Txs per block**: min=`8`, avg=`140.7`, max=`477`

## 5. Lossless Edge-Case Checklist (Auto-Derived Findings)

Review EVERY item below before finalizing the binary format encoder/decoder:

1. **Top-level array framing**: Prefix `"["`, separator `"\n,"` (1 types), suffix `"\n]"` (NO trailing newline if suffix is `\n]`).
2. **Whitespace**: `0` unquoted whitespace bytes inside blocks.
3. **Key ordering**: `0` lexicographic key-order violations across `7373811` objects. ALL objects are 100% strictly ASCII key-sorted!
4. **Duplicate keys**: `0` duplicate keys detected.
5. **String escapes**: `613` strings contain backslash escapes (HTML escapes `\u003c/3e/26`: `0`, raw HTML `<>&`: `2`, raw non-ASCII: `2`). Must match exact escaping rules (Go `encoding/json` vs raw UTF-8)!
6. **Float / `uiAmount` serialization**: Total floats=`897690`, Go `encoding/json` match=`873272`, `strconv 'g'` match=`592276`, `strconv 'f'` match=`846614`, trailing `.0`=`15112`, sci-notation=`35964`. `TB uiAmountString` deterministic match=`737133/737133` (mismatches=`0`), `TB uiAmount` GoJSON match=`655607/670193` (nulls=`66940`).
7. **Base58 round-trip**: `accountKeys` canon32=`2024855/2024855`, `signatures` canon64=`169276/169276`, `recentBlockhash` canon32=`140710/140710`, top raw `data` invalidB58=`0`, inner raw `data` invalidB58=`0`.
8. **`accountKeys` duplicates & ordering**: Txs with dup pubkeys in `accountKeys`=`0`, canonical 6-tier ordering violations=`2169`.
9. **`meta.status` vs `meta.err`**: mismatches=`0`.
10. **`stackHeight` null vs omitted vs integer**: Top=map[1:670454] | Inner=map[2:553721 3:57086 4:4094 5:33].
11. **Optional/null field distinction**: Check Section 2 table for fields that are sometimes `null` vs omitted (e.g., `meta.rewards`, `meta.computeUnitsConsumed`, `meta.costUnits`, `tokenBalances[].owner`, `tokenBalances[].programId`, `uiAmount`, `stackHeight`, `tx.version`).
12. **Intra-tx pubkey misses**: Raw accounts not in `tx.accountKeys` = top `0` + inner `0`; parsed `info` pubkeys not in `tx.accountKeys` = `868`; `tokenBalances` mint/owner/programId not in `tx.accountKeys` = `23435`/`13399`/`10`.

## 6. Deep Targeted Audits (Exact Serialization & Invariant Verification)

### 6.1 Exact `uiAmount` Rust-`ryu` Deterministic Derivation Proof

Testing Rust `serde_json`/`ryu` `f64` formatting rules (`min_kk=-5`, `max_kk=16`, `.0` on whole numbers, no leading zero in exponent):

- **`meta.{pre,post}TokenBalances[].uiTokenAmount`** (total=`737133`):
  - `amount == "0"` & `uiAmount == null`: `66940` | `amount == "0"` & non-null: `0` | `amount != "0"` & null: `0`
  - Non-null `uiAmount` (`670193` total):
    - `ryu(float64(uint64(amount)) / 10^decimals)`: **`670193 / 670193` (`100.000000%`, mismatches=`0`)**
    - `ryu(parseFloat(uiAmountString))`: **`668689 / 670193` (`99.775587%`, mismatches=`1504`)**
    - `ryu(min_kk=-4, max_kk=16)` on div: `669318 / 670193` (`99.869441%`)
    - `ryu(str)` mismatch samples (first 10):
      - `amt=10823307016897985 dec=6 raw=10823307016.897984 ryuStr=10823307016.897985 ryuDiv=10823307016.897984`
      - `amt=9232910102076527 dec=6 raw=9232910102.076529 ryuStr=9232910102.076527 ryuDiv=9232910102.076529`
      - `amt=9232907921247385 dec=6 raw=9232907921.247383 ryuStr=9232907921.247385 ryuDiv=9232907921.247383`
      - `amt=218916411215298342 dec=9 raw=218916411.21529832 ryuStr=218916411.21529835 ryuDiv=218916411.21529832`
      - `amt=42982206080410789 dec=9 raw=42982206.08041079 ryuStr=42982206.080410786 ryuDiv=42982206.08041079`
      - `amt=9183784810727307 dec=6 raw=9183784810.727308 ryuStr=9183784810.727306 ryuDiv=9183784810.727308`
      - `amt=10804934991243571 dec=6 raw=10804934991.243572 ryuStr=10804934991.24357 ryuDiv=10804934991.243572`
      - `amt=10784497778713001 dec=6 raw=10784497778.713 ryuStr=10784497778.713001 ryuDiv=10784497778.713`
      - `amt=10784497778713001 dec=6 raw=10784497778.713 ryuStr=10784497778.713001 ryuDiv=10784497778.713`
      - `amt=9168298103185457 dec=6 raw=9168298103.185455 ryuStr=9168298103.185457 ryuDiv=9168298103.185455`
- **`parsed.info.{tokenAmount,feeAmount}`** (total=`227497`):
  - When `amount == "0"`, `uiAmount` raw tokens: map[0.0:34]
  - `ryu(float64(uint64(amount)) / 10^decimals)`: **`227497 / 227497` (`100.000000%`, mismatches=`0`)**
  - `ryu(parseFloat(uiAmountString))`: **`227495 / 227497` (`99.999121%`, mismatches=`2`)**

### 6.2 `version` <-> `addressTableLookups` & LUT Coupling
- `version == 0` with `addressTableLookups`: `67709` | without: `0`
- `version == "legacy"` with `addressTableLookups`: `0` | without: `73001`
- Total LUT lookup entries: `39435` | Unique LUT `accountKey`s: `3270` | Valid canonical 32B Base58: `39435 / 39435` | Max index in LUT: `255` (fits in `uint8`: `true`)
- `sum(len(writableIndexes)) == count(accountKeys[source=lookupTable,w=true])`: match=`67696`, mismatch=`13`
- `sum(len(readonlyIndexes)) == count(accountKeys[source=lookupTable,w=false])`: match=`67696`, mismatch=`13`

### 6.3 `accountKeys` Ordering Violations (Demoted Writable Accounts)
- Total tier-inversion transitions across all 2,169 violating txs; top 15 demoted pubkeys causing `readonly -> writable` inversions:
  - `LBUZKhRxPF3XUpBCjp4YzTKgLccjZhTSDM9YuVaPwxo`: `2062`
  - `11111111111111111111111111111111`: `17`
  - `FLASHX8DrLbgeR8FcfNV1F5krxYcYMUdBkrP1EPBtxB9`: `17`
  - `sa12qbQyuQqEaDcEqEPKmZEGTdzSMaqj87nKRYbE3QE`: `17`
  - `JUP6LkbZbjS1jKKwapdHNy74zcZ3tLUZoi5QNyVTaV4`: `16`
  - `TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA`: `13`
  - `cpamdpZCGKUy5JxQXB4dcpGPiikHawvSWAd6mEn1sGG`: `10`
  - `HuTkmnrv4zPnArMqpbMbFhfwzTR7xfWQZHH1aQKzDKFZ`: `5`
  - `Fuww9mfc8ntAwxPUzFia7VJFAdvLppyZwhPJoXySZXf7`: `4`
  - `proVF4pMXVaYqmy4NjniPh4pqKNfMmsihgd4wdkCX3u`: `4`
  - `Gmso1uvJnLbawvw7yezdfCDcPydwW2s2iqG3w6MDucLo`: `2`
  - `ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL`: `1`
  - `AveaiuA1emN71q9mS2QQ9BEWNAAHmp8sHSvwLFHQjufM`: `1`

### 6.4 `tokenBalances` Ordering & Rare Misses
- `preTokenBalances` strictly sorted by `accountIndex`: sorted=`63935`, unsorted=`0`
- `postTokenBalances` strictly sorted by `accountIndex`: sorted=`58367`, unsorted=`0`
- `tokenBalances[].programId` not in `tx.accountKeys` samples: [TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb]
- `parsed.info.*` 32B pubkey misses by `type.field`: [{extendLookupTable.newAddresses[] 848} {setAuthority.newAuthority 20}]

### 6.5 `meta.returnData`, `costUnits - computeUnitsConsumed`, and Hot Instruction Payloads
- `meta.returnData`: total=`2662`, encoding tag dist=map[base64:2662], canonical Base64=`2662/2662`, `programId` in `tx.accountKeys`=`2662/2662`, total decoded binary=`295998` B (289.06 KiB)
- `costUnits - computeUnitsConsumed`: min=`1031`, max=`49294`, top 10 deltas: `+2111`:9303(6.6%), `+1340`:8159(5.8%), `+1331`:5917(4.2%), `+1386`:5837(4.1%), `+6615`:5769(4.1%), `+6917`:4644(3.3%), `+6912`:4113(2.9%), `+8216`:3876(2.8%), `+1342`:3875(2.8%), `+6614`:3478(2.5%)
- `ComputeBudget` raw instructions: count=`234424`, tag distribution (1st byte): tag=2:112428 tag=3:74818 tag=4:46350 tag=1:828 
- Inner raw Anchor `emit_cpi!` events (`e445a52e51cb9a1d`): count=`65674`, raw Base58 data=`31967593` B (30.49 MiB); top 10 2nd-8B event discriminators:
  - `3e2f370aa503dc2a`: `22631`
  - `67f4521f2cf57777`: `21193`
  - `40c6cde8260871e2`: `5637`
  - `2e7452d7941b544d`: `4861`
  - `516ce3becdd00ac4`: `4861`
  - `bd4233a826507599`: `1968`
  - `982f4eebc0606e6a`: `1950`
  - `bddb7fd34ee661ee`: `629`
  - `0c86265da7972a45`: `422`
  - `929fbdac925838f4`: `332`
- Inner raw `pfee` events (`e7257e55cf5b3f34`): count=`44452`, raw Base58 data=`2089244` B (1.99 MiB)
- Raw HTML-char strings (`<`, `>`, `&`): [">"]
- Raw non-ASCII UTF-8 strings: ["影子在风里，轻轻落成诗。  \n"]

## 7. Actionable Compression Targets & Entropy Floor (for `zstd -15 strategy=lazy`)

### 7.1 Cryptographic Entropy Floor
- Unique 64-byte Ed25519 signatures: `169276 × 64 B` = **10.33 MiB** (`10833664` B)
- Global union of unique 32-byte pubkeys: `185033 × 32 B` = **5.65 MiB** (`5921056` B)
- Unique 32-byte blockhashes/RBHs: `3451 × 32 B` = **107.84 KiB** (`110432` B)
- **Hard cryptographic randomness floor**: **~16.08 MiB** (`1.59%` of raw 1,011.89 MiB JSON). Every other byte in the remaining ~995.81 MiB is structured/compressible!

### 7.2 Ranked High-ROI Lossless Transformations

1. **Eliminate JSON Syntax & Keys (`373.33 MiB`, `36.89%`)**: Fixed binary framing + typed records eliminate all object keys (`293.52 MiB`), punctuation (`47.46 MiB`), and value quotes (`32.34 MiB`). Because all `7,373,811` objects are 100% strictly ASCII key-sorted with 0 whitespace inside blocks, JSON reconstruction is deterministic.
2. **Global Pubkey Dictionary + Intra-Tx `uint8` `accountKeys` Indexing (`~350+ MiB` raw -> `~12-15 MiB` pre-zstd)**:
   - Global pubkey union is only `185,033` unique 32B keys (`5.65 MiB`). Top 1,000 cover `74.33%` of `accountKeys`; top 10,000 cover `87.49%`. Frequency-sorted dict IDs give 1-2 byte varint indices.
   - Within every tx (`max 64` accountKeys): **100.00%** of instruction `programId`s (`1,285,388`), **100.00%** of raw `accounts[]` (`2,533,638`), **99.96%** of `parsed.info` pubkeys (`2,368,423/2,369,291`), **96.82%** of `tokenBalances.mint`, **98.18%** of `tokenBalances.owner`, and **100.00%** of `returnData.programId` map to a **1-byte `uint8` index** into `tx.accountKeys` (with an escape code to global dict ID for the rare misses).
3. **Typed Binary Encoding for Parsed Instructions (`257.03 MiB`, `24.22%`)**:
   - Only `53` distinct `(program:type)` shapes exist; top 14 cover `99.5%` (`spl-token:transferChecked` alone is `102.50 MiB`). `program` is 100% deterministic from `programId`; top-level `stackHeight` is always `1`.
   - Encode hot parsed types with compact typed structs + `uint8` `accountKeys` indices + varint integers, plus a lossless generic fallback for rare/future types.
4. **Drop Redundant Derived & Constant Fields (`~70+ MiB` raw -> `~0 B`)**:
   - **ALL `964,630` `uiAmount` & `uiAmountString` fields** (`meta.*TokenBalances` + `parsed.info.{tokenAmount,feeAmount}`) are **100.000000%** deterministically reconstructible from `(uint64 amount, uint8 decimals)` using `deriveUiAmountString` + Rust `ryu(float64(amount)/10^decimals)` (emitting `null` iff `amount==0` in `tokenBalances` and `0.0` in `parsed.info`).
   - `meta.err == null`, `meta.status == {"Ok":null}`, `meta.rewards == null` are 100% invariant (encode as 1-bit fast-path flags with fallback).
   - `tokenBalances[].programId` is 100% one of 2 programs (`Tokenkeg` / `TokenzQd`) -> 1 bit (`40.07 MiB` -> `~92 KiB`).
   - `version == 0` <=> `addressTableLookups` key present (100%); `block.previousBlockhash == prev.blockhash` (100%); `blockNumber`/`parentSlot`/`blockHeight` are pure `+1` deltas; `recentBlockhash` hits this file's own `blockhash` table `91.16%` of the time.
5. **Unify `preTokenBalances` & `postTokenBalances` (`213.28 MiB`, `21.08%`)**:
   - Both arrays are **100.00% sorted ascending by `accountIndex`**, and `99.04%` of `postTokenBalances` share identical `(accountIndex, mint, owner, programId, decimals)` with `preTokenBalances` (`18.22%` even have unchanged `amount`). Unifying into one table per tx with a 2-bit state (`preOnly`/`postOnly`/`unchanged`/`changed`) + zigzag delta `postAmount - preAmount` halves metadata immediately.
6. **Base58 -> Raw Binary for Raw Instruction `data` (`60.88 MiB` -> `44.66 MiB` binary) & Signatures (`16.54 MiB` -> `10.33 MiB`)**:
   - 100.00% canonical Base58. Decoding `data` exposes exact binary alignment for `ComputeBudget` (`234,424` tiny 5B/9B instructions) and Anchor `emit_cpi!` inner events (`65,674` instructions = `30.49 MiB` raw Base58, dominated by 2 event structs).
7. **Delta-Code `preBalances`/`postBalances` (`35.93 MiB`, `3.55%`) & Columnarize Streams for `zstd -15 strategy=lazy`**:
   - `84.09%` of `postBalances == preBalances`; `56.88%` of `preBalances[0] - postBalances[0] == fee`; top static program/mint/rent balances repeat tens of thousands of times (per-pubkey last-seen balance cache or columnar delta coding crushes `preBalances`).
   - **Crucial for `zstd` `lazy` strategy**: Place high-entropy streams (`signatures`, `pubkeyDict` 32B values, `blockhashes`) in dedicated contiguous sections SEPARATE from structured columnar streams (`accountKeyIndices`, `flags`, `balances`, `tokenBalances`, `parsedInstr`, `rawInstrMeta`, `rawInstrData`) so random crypto bytes don't pollute zstd's LZ77 sliding window or Huffman frequency tables.
