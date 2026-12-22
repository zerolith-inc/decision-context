use crate::*;
use serde_json::Value;
use std::{collections::BTreeSet, io::Read, path::PathBuf, sync::Arc};
pub trait Provider: Send + Sync {
    fn config(&self) -> &ProviderConfig;
    fn fetch(&self, input: Value) -> Task<'_, Vec<ContextChunk>>;
}
struct Custom<F>(ProviderConfig, F);
impl<F, Fut> Provider for Custom<F>
where
    F: Fn(Value) -> Fut + Send + Sync,
    Fut: Future<Output = Result<Vec<ContextChunk>, Error>> + Send + 'static,
{
    fn config(&self) -> &ProviderConfig {
        &self.0
    }
    fn fetch(&self, input: Value) -> Task<'_, Vec<ContextChunk>> {
        Box::pin((self.1)(input))
    }
}
pub fn fn_provider<F, Fut>(config: ProviderConfig, f: F) -> Arc<dyn Provider>
where
    F: Fn(Value) -> Fut + Send + Sync + 'static,
    Fut: Future<Output = Result<Vec<ContextChunk>, Error>> + Send + 'static,
{
    Arc::new(Custom(config, f))
}
macro_rules! provider {
    ($name:ident) => {
        impl Provider for $name {
            fn config(&self) -> &ProviderConfig {
                &self.config
            }
            fn fetch(&self, _: Value) -> Task<'_, Vec<ContextChunk>> {
                Box::pin(self.load())
            }
        }
    };
}
pub struct InlineProvider {
    pub config: ProviderConfig,
    pub chunks: Vec<ContextChunk>,
}
impl InlineProvider {
    pub fn new(chunks: Vec<ContextChunk>) -> Self {
        Self {
            config: ProviderConfig {
                timeout_ms: 1000,
                ..ProviderConfig::new("inline")
            },
            chunks,
        }
    }
    pub fn from_map(data: Map<Value>) -> Self {
        Self::new(
            data.into_iter()
                .map(|(k, mut v)| {
                    v.sort_all_objects();
                    ContextChunk::new(
                        k,
                        match v {
                            Value::String(s) => s,
                            _ => serde_json::to_string_pretty(&v).unwrap(),
                        },
                    )
                })
                .collect(),
        )
    }
    async fn load(&self) -> Result<Vec<ContextChunk>, Error> {
        Ok(self.chunks.clone())
    }
}
provider!(InlineProvider);
#[derive(Clone)]
pub struct FilesProvider {
    pub config: ProviderConfig,
    pub paths: Vec<String>,
    pub base_dir: Option<PathBuf>,
    pub max_bytes_per_file: usize,
}
fn io_error(e: std::io::Error) -> Error {
    Error::Provider(e.to_string())
}
fn decode(mut bytes: Vec<u8>) -> String {
    if let Err(err) = std::str::from_utf8(&bytes)
        && err.error_len().is_none()
    {
        bytes.truncate(err.valid_up_to())
    }
    String::from_utf8_lossy(&bytes).into_owned()
}
impl FilesProvider {
    pub fn new(paths: Vec<String>) -> Self {
        Self {
            config: ProviderConfig::new("files"),
            paths,
            base_dir: None,
            max_bytes_per_file: 512 * 1024,
        }
    }
    async fn load(&self) -> Result<Vec<ContextChunk>, Error> {
        let p = self.clone();
        tokio::task::spawn_blocking(move || p.read())
            .await
            .map_err(|_| Error::Provider("file task failed".into()))?
    }
    fn read(&self) -> Result<Vec<ContextChunk>, Error> {
        let base = self
            .base_dir
            .as_ref()
            .map(|b| b.canonicalize())
            .transpose()
            .map_err(io_error)?;
        let mut paths = BTreeSet::new();
        for pattern in &self.paths {
            let mut p = PathBuf::from(pattern);
            if let Some(b) = &base {
                if p.components().any(|c| c == std::path::Component::ParentDir)
                    || p.is_absolute() && !p.starts_with(b)
                {
                    return Err(Error::Provider("path outside base directory".into()));
                }
                if !p.is_absolute() {
                    p = b.join(p)
                }
            }
            if p.exists() || !pattern.contains(['*', '?', '[']) {
                paths.insert(p);
            } else {
                let expr = if let Some(b) = &base {
                    format!(
                        "{}/{}",
                        glob::Pattern::escape(&b.to_string_lossy()),
                        p.strip_prefix(b).unwrap().display()
                    )
                } else {
                    pattern.clone()
                };
                for item in glob::glob(&expr).map_err(|e| Error::Provider(e.to_string()))? {
                    paths.insert(item.map_err(|e| Error::Provider(e.to_string()))?);
                }
            }
        }
        let mut chunks = Map::new();
        for p in paths {
            let real = p.canonicalize().map_err(io_error)?;
            if base.as_ref().is_some_and(|b| !real.starts_with(b)) {
                return Err(Error::Provider("path outside base directory".into()));
            }
            if !real.is_file() {
                continue;
            }
            let path = base
                .as_ref()
                .and_then(|b| p.strip_prefix(b).ok())
                .unwrap_or(&p)
                .components()
                .collect::<PathBuf>()
                .to_string_lossy()
                .replace('\\', "/");
            let mut bytes = vec![];
            std::fs::File::open(real)
                .map_err(io_error)?
                .take(self.max_bytes_per_file as u64)
                .read_to_end(&mut bytes)
                .map_err(io_error)?;
            if bytes.contains(&0) {
                continue;
            }
            let mut c = ContextChunk::new(format!("file:{path}"), decode(bytes));
            c.metadata.insert("path".into(), path.clone());
            chunks.insert(path, c);
        }
        Ok(chunks.into_values().collect())
    }
}
provider!(FilesProvider);

pub struct HttpProvider {
    pub config: ProviderConfig,
    pub url: String,
    pub method: reqwest::Method,
    pub headers: reqwest::header::HeaderMap,
    pub body: Option<Vec<u8>>,
    pub id: Option<String>,
    pub extract_text: bool,
    pub max_bytes: usize,
}
impl HttpProvider {
    pub fn new(url: impl Into<String>) -> Self {
        Self {
            config: ProviderConfig::new("http"),
            url: url.into(),
            method: reqwest::Method::GET,
            headers: Default::default(),
            body: None,
            id: None,
            extract_text: true,
            max_bytes: 2097152,
        }
    }
    async fn load(&self) -> Result<Vec<ContextChunk>, Error> {
        let mut req = reqwest::Client::new()
            .request(self.method.clone(), &self.url)
            .headers(self.headers.clone());
        if let Some(body) = &self.body {
            req = req.body(body.clone())
        }
        let mut r = req.send().await?;
        if !r.status().is_success() {
            return Err(Error::Status(r.status().as_u16()));
        }
        let ct = r
            .headers()
            .get("content-type")
            .and_then(|s| s.to_str().ok())
            .unwrap_or_default()
            .to_owned();
        let mut data = vec![];
        while data.len() < self.max_bytes {
            let Some(b) = r.chunk().await? else { break };
            data.extend_from_slice(&b[..b.len().min(self.max_bytes - data.len())])
        }
        let mut content = decode(data);
        if self.extract_text
            && matches!(
                ct.split(';')
                    .next()
                    .unwrap()
                    .trim()
                    .to_ascii_lowercase()
                    .as_str(),
                "text/html" | "application/xhtml+xml"
            )
        {
            content = html_text(&content)
        }
        let mut c = ContextChunk::new(self.id.as_ref().unwrap_or(&self.url), content);
        c.metadata = [
            ("url".into(), self.url.clone()),
            ("status".into(), r.status().as_u16().to_string()),
            ("content_type".into(), ct),
        ]
        .into();
        Ok(vec![c])
    }
}
provider!(HttpProvider);
fn entity(name: &str) -> Option<char> {
    Some(match name {
        "amp" => '&',
        "quot" => '"',
        "apos" => '\'',
        "lt" => '<',
        "gt" => '>',
        "nbsp" => ' ',
        "copy" => '©',
        "reg" => '®',
        "mdash" => '—',
        "ndash" => '–',
        "hellip" => '…',
        _ => {
            let s = name.strip_prefix('#')?;
            let n = if let Some(hex) = s.strip_prefix(['x', 'X']) {
                u32::from_str_radix(hex, 16).ok()?
            } else {
                s.parse().ok()?
            };
            char::from_u32(n)?
        }
    })
}
fn html_text(mut s: &str) -> String {
    let mut out = String::new();
    while !s.is_empty() {
        if s.starts_with("<!--") {
            s = s.split_once("-->").map_or("", |x| x.1);
            continue;
        }
        if s.starts_with('<')
            && let Some((tag, rest)) = s.split_once('>')
        {
            s = rest;
            let name = tag[1..]
                .trim()
                .trim_matches('/')
                .split_whitespace()
                .next()
                .unwrap_or_default()
                .to_ascii_lowercase();
            match name.as_str() {
                "script" | "style" | "noscript" if !tag.starts_with("</") => {
                    let end = format!("</{name}>");
                    s = s
                        .match_indices('<')
                        .find_map(|(i, _)| {
                            s.get(i..i + end.len())
                                .filter(|x| x.eq_ignore_ascii_case(&end))
                                .map(|_| &s[i + end.len()..])
                        })
                        .unwrap_or("")
                }
                "br" | "div" | "p" | "section" | "article" | "header" | "footer" | "main"
                | "nav" | "li" | "hr" | "ul" | "ol" | "table" | "tr" | "td" | "th" | "pre"
                | "blockquote" | "h1" | "h2" | "h3" | "h4" | "h5" | "h6" => out.push('\n'),
                _ => {}
            }
            continue;
        }
        if s.starts_with('&')
            && let Some(end) = s.bytes().take(16).position(|x| x == b';')
            && let Some(c) = entity(&s[1..end])
        {
            out.push(c);
            s = &s[end + 1..];
            continue;
        }
        let c = s.chars().next().unwrap();
        out.push(if c.is_whitespace() { ' ' } else { c });
        s = &s[c.len_utf8()..];
    }
    out.lines()
        .map(|s| s.split_whitespace().collect::<Vec<_>>().join(" "))
        .filter(|s| !s.is_empty())
        .collect::<Vec<_>>()
        .join("\n")
}
pub enum GitHubTarget {
    Issue(u64),
    Pull(u64),
    Repo,
    Readme,
}
pub struct GitHubProvider {
    pub config: ProviderConfig,
    pub owner: String,
    pub repo: String,
    pub target: GitHubTarget,
    pub api_base_url: String,
    pub token: Option<String>,
}
impl GitHubProvider {
    pub fn new(owner: impl Into<String>, repo: impl Into<String>, target: GitHubTarget) -> Self {
        Self {
            config: ProviderConfig {
                timeout_ms: 8000,
                ..ProviderConfig::new("github")
            },
            owner: owner.into(),
            repo: repo.into(),
            target,
            api_base_url: "https://api.github.com".into(),
            token: std::env::var("GITHUB_TOKEN").ok(),
        }
    }
    pub fn from_url(url: &str) -> Result<Self, Error> {
        let invalid = || Error::Invalid("invalid_github_url");
        let u = reqwest::Url::parse(url).map_err(|_| invalid())?;
        if u.host_str() != Some("github.com") {
            return Err(invalid());
        }
        let parts: Vec<_> = u.path().trim_matches('/').split('/').collect();
        let [owner, repo, tail @ ..] = parts.as_slice() else {
            return Err(invalid());
        };
        let target = match tail {
            [] if u.fragment() == Some("readme") => GitHubTarget::Readme,
            [] => GitHubTarget::Repo,
            ["issues", n] => GitHubTarget::Issue(n.parse().map_err(|_| invalid())?),
            ["pull", n, ..] => GitHubTarget::Pull(n.parse().map_err(|_| invalid())?),
            ["readme"] => GitHubTarget::Readme,
            ["blob", .., file] if file.to_ascii_lowercase().starts_with("readme") => {
                GitHubTarget::Readme
            }
            _ => return Err(invalid()),
        };
        Ok(Self::new(*owner, *repo, target))
    }
    async fn load(&self) -> Result<Vec<ContextChunk>, Error> {
        let slug = format!("{}/{}", self.owner, self.repo);
        let (path, id) = match self.target {
            GitHubTarget::Issue(n) => (format!("/issues/{n}"), format!("issue-{n}")),
            GitHubTarget::Pull(n) => (format!("/pulls/{n}"), format!("pr-{n}")),
            GitHubTarget::Repo => (String::new(), "repo".into()),
            GitHubTarget::Readme => ("/readme".into(), "readme".into()),
        };
        let mut req = reqwest::Client::new()
            .get(format!(
                "{}/repos/{slug}{path}",
                self.api_base_url.trim_end_matches('/')
            ))
            .header("User-Agent", "decision-context/0.1")
            .header("X-GitHub-Api-Version", "2022-11-28")
            .header(
                "Accept",
                if matches!(self.target, GitHubTarget::Readme) {
                    "application/vnd.github.raw+json"
                } else {
                    "application/vnd.github+json"
                },
            );
        if let Some(t) = &self.token
            && !t.is_empty()
        {
            req = req.bearer_auth(t)
        }
        let r = req.send().await?;
        if !r.status().is_success() {
            return Err(Error::Status(r.status().as_u16()));
        }
        Ok(vec![ContextChunk::new(
            format!("github:{slug}#{id}"),
            r.text().await?,
        )])
    }
}
provider!(GitHubProvider);
