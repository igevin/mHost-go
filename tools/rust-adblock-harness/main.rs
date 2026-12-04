// 广告屏蔽引擎的 Rust/Go 差分测试 harness。
//
// 从 stdin 读语料，输出每个查询的动作与最终计数器。语料格式（每行一条，
// `#` 开头是注释）：
//
//	zero <domain>    0.0.0.0 来源的规则
//	nx <domain>      NXDOMAIN 来源的规则
//	wl <domain>      白名单
//	query <domain>   查询（按出现顺序输出动作）
//
// 输出：每个 query 一行 `none` / `zero_address` / `nxdomain`，最后一行
// `stats <zero_addr> <nxdomain> <whitelist> <misses>`。
//
// 引擎代码原样取自源项目（mhost-dns crate 的 adblock.rs + trie.rs），只把
// parking_lot::RwLock 换成 std::sync::RwLock —— 匹配语义一个字都没改。
// 构建方式见同目录的 generate.sh。

mod adblock;
mod trie;

use std::collections::{HashMap, HashSet};
use std::io::{self, BufRead, Write};
use std::net::IpAddr;

use adblock::{AdBlockAction, AdBlockEngine};

fn main() {
    let stdin = io::stdin();
    let mut zero: HashMap<String, IpAddr> = HashMap::new();
    let mut nx: HashSet<String> = HashSet::new();
    let mut wl: HashSet<String> = HashSet::new();
    let mut queries: Vec<String> = Vec::new();

    for line in stdin.lock().lines() {
        let line = line.unwrap();
        let line = line.trim();
        if line.is_empty() || line.starts_with('#') {
            continue;
        }
        let (kind, domain) = match line.split_once(' ') {
            Some(parts) => parts,
            None => panic!("malformed corpus line: {}", line),
        };
        match kind {
            "zero" => {
                zero.insert(domain.to_string(), IpAddr::from([0, 0, 0, 0]));
            }
            "nx" => {
                nx.insert(domain.to_string());
            }
            "wl" => {
                wl.insert(domain.to_string());
            }
            "query" => queries.push(domain.to_string()),
            other => panic!("unknown corpus directive: {}", other),
        }
    }

    let engine = AdBlockEngine::new();
    engine.rebuild(zero, nx, wl);
    engine.set_enabled(true);

    let stdout = io::stdout();
    let mut out = stdout.lock();
    for query in &queries {
        let action = match engine.check(query) {
            None => "none",
            Some(AdBlockAction::NxDomain) => "nxdomain",
            Some(AdBlockAction::ZeroAddress(_)) => "zero_address",
        };
        writeln!(out, "{}", action).unwrap();
    }
    let stats = engine.stats();
    writeln!(
        out,
        "stats {} {} {} {}",
        stats.hits_zero_addr, stats.hits_nxdomain, stats.hits_whitelist, stats.misses
    )
    .unwrap();
}
