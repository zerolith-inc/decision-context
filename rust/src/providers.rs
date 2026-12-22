use crate::*;
use base64::{Engine, engine::general_purpose::STANDARD};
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
                .filter(|c| *c != std::path::Component::CurDir)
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
fn html_text(s: &str) -> String {
    use html5gum::{State, Token, Tokenizer};
    let mut tokenizer = Tokenizer::new(s);
    let mut out = String::new();
    let mut hidden = None;
    while let Some(Ok(token)) = tokenizer.next() {
        let name = match token {
            Token::EndTag(tag) if hidden.as_ref() == Some(&tag.name) => {
                hidden = None;
                continue;
            }
            _ if hidden.is_some() => continue,
            Token::StartTag(tag)
                if matches!(
                    &tag.name[..],
                    b"script" | b"style" | b"noscript" | b"iframe"
                ) =>
            {
                if !tag.self_closing {
                    tokenizer.set_state(if &tag.name[..] == b"script" {
                        State::ScriptData
                    } else {
                        State::RawText
                    });
                    hidden = Some(tag.name);
                }
                continue;
            }
            Token::StartTag(tag) => tag.name,
            Token::EndTag(tag) => tag.name,
            Token::String(text) => {
                out.extend(
                    String::from_utf8_lossy(&text.value)
                        .chars()
                        .map(|c| if c.is_whitespace() { ' ' } else { c }),
                );
                continue;
            }
            _ => continue,
        };
        if matches!(
            String::from_utf8_lossy(&name).as_ref(),
            "br" | "div"
                | "p"
                | "section"
                | "article"
                | "header"
                | "footer"
                | "main"
                | "nav"
                | "li"
                | "hr"
                | "ul"
                | "ol"
                | "table"
                | "tr"
                | "td"
                | "th"
                | "pre"
                | "blockquote"
                | "h1"
                | "h2"
                | "h3"
                | "h4"
                | "h5"
                | "h6"
        ) {
            out.push('\n');
        }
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
    pub include_comments: bool,
    pub include_files: bool,
    pub api_base_url: String,
    pub token: Option<String>,
}
impl GitHubProvider {
    pub fn new(
        owner: impl Into<String>,
        repo: impl Into<String>,
        target: GitHubTarget,
    ) -> Result<Self, Error> {
        let owner = owner.into();
        let repo = repo.into();
        Self::validate_slug(&owner, &repo)?;
        Ok(Self {
            include_comments: false,
            include_files: false,
            config: ProviderConfig {
                timeout_ms: 8000,
                ..ProviderConfig::new("github")
            },
            owner,
            repo,
            target,
            api_base_url: "https://api.github.com".into(),
            token: std::env::var("GITHUB_TOKEN").ok(),
        })
    }
    fn validate_slug(owner: &str, repo: &str) -> Result<(), Error> {
        for part in [owner, repo] {
            if matches!(part, "" | "." | "..")
                || !part
                    .bytes()
                    .all(|b| b.is_ascii_alphanumeric() || b"._-".contains(&b))
            {
                return Err(Error::Invalid("invalid_github_url"));
            }
        }
        Ok(())
    }
    pub fn from_url(url: &str) -> Result<Self, Error> {
        let invalid = || Error::Invalid("invalid_github_url");
        let u = reqwest::Url::parse(url).map_err(|_| invalid())?;
        if u.host_str() != Some("github.com") {
            return Err(invalid());
        }
        // URL parsing removes dot segments before we can validate them.
        let raw_path = url
            .split(['?', '#'])
            .next()
            .and_then(|s| s.split_once("://"))
            .and_then(|(_, rest)| rest.split_once('/'))
            .map(|(_, path)| path)
            .ok_or_else(invalid)?;
        if u.path().strip_prefix('/') != Some(raw_path) {
            return Err(invalid());
        }
        let parts: Vec<_> = raw_path.trim_end_matches('/').split('/').collect();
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
        Self::new(*owner, *repo, target)
    }
    async fn get(&self, url: &str) -> Result<reqwest::Response, Error> {
        let mut req = reqwest::Client::new()
            .get(url)
            .header("User-Agent", "decision-context/0.1")
            .header("X-GitHub-Api-Version", "2022-11-28")
            .header("Accept", "application/vnd.github+json");
        if let Some(t) = &self.token
            && !t.is_empty()
        {
            req = req.bearer_auth(t)
        }
        let r = req.send().await?;
        if !r.status().is_success() {
            return Err(Error::Status(r.status().as_u16()));
        }
        Ok(r)
    }
    async fn load(&self) -> Result<Vec<ContextChunk>, Error> {
        Self::validate_slug(&self.owner, &self.repo)?;
        let slug = format!("{}/{}", self.owner, self.repo);
        let (path, id) = match self.target {
            GitHubTarget::Issue(n) => (format!("/issues/{n}"), format!("issue-{n}")),
            GitHubTarget::Pull(n) => (format!("/pulls/{n}"), format!("pr-{n}")),
            GitHubTarget::Repo => (String::new(), "repo".into()),
            GitHubTarget::Readme => ("/readme".into(), "readme".into()),
        };
        let url = format!(
            "{}/repos/{slug}{path}",
            self.api_base_url.trim_end_matches('/')
        );
        let response = self.get(&url).await?;
        let content = match self.target {
            GitHubTarget::Readme => {
                let raw = response.text().await?;
                match serde_json::from_str::<Value>(&raw) {
                    Ok(v) if v["encoding"] == "base64" => {
                        let mut encoded = v["content"].as_str().ok_or(Error::Protocol)?.to_owned();
                        encoded.retain(|c| !c.is_ascii_whitespace());
                        decode(STANDARD.decode(encoded).map_err(|_| Error::Protocol)?)
                    }
                    _ => raw,
                }
            }
            GitHubTarget::Repo => {
                let repo = response.json::<Value>().await?;
                let mut text = format!(
                    "# {}\n\n{}",
                    repo["full_name"].as_str().unwrap_or(&slug),
                    repo["description"].as_str().unwrap_or_default()
                );
                let mut fields = vec![];
                if let Some(language) = repo["language"].as_str() {
                    fields.push(format!("Language: {language}"));
                }
                if let Some(stars) = repo["stargazers_count"].as_u64() {
                    fields.push(format!("Stars: {stars}"));
                }
                if let Some(branch) = repo["default_branch"].as_str() {
                    fields.push(format!("Default branch: {branch}"));
                }
                if !fields.is_empty() {
                    text.push_str("\n\n");
                    text.push_str(&fields.join("\n"));
                }
                text
            }
            GitHubTarget::Issue(_) | GitHubTarget::Pull(_) => {
                let item = response.json::<Value>().await?;
                let mut text = format!(
                    "# {}\n\n{}",
                    item["title"].as_str().unwrap_or_default(),
                    item["body"].as_str().unwrap_or_default()
                );
                let section = match self.target {
                    GitHubTarget::Issue(_) if self.include_comments => {
                        Some(("comments", "Comments"))
                    }
                    GitHubTarget::Pull(_) if self.include_files => Some(("files", "Files")),
                    _ => None,
                };
                if let Some((suffix, title)) = section {
                    let entries = self
                        .get(&format!("{url}/{suffix}"))
                        .await?
                        .json::<Vec<Value>>()
                        .await?;
                    if !entries.is_empty() {
                        text.push_str(&format!("\n\n## {title}\n"));
                        for entry in entries {
                            let line = match self.target {
                                GitHubTarget::Issue(_) => format!(
                                    "{}: {}",
                                    entry["user"]["login"].as_str().unwrap_or_default(),
                                    entry["body"].as_str().unwrap_or_default()
                                ),
                                _ => format!(
                                    "{} ({}, +{}/-{})",
                                    entry["filename"].as_str().unwrap_or_default(),
                                    entry["status"].as_str().unwrap_or_default(),
                                    entry["additions"].as_u64().unwrap_or_default(),
                                    entry["deletions"].as_u64().unwrap_or_default()
                                ),
                            };
                            text.push_str("\n- ");
                            text.push_str(&line);
                        }
                    }
                }
                text
            }
        };
        Ok(vec![ContextChunk::new(
            format!("github:{slug}#{id}"),
            content,
        )])
    }
}
provider!(GitHubProvider);

#[test]
fn html_visible_text() {
    assert_eq!(
        html_text(
            r#"<p>5 < 10 and 20 > 15</p><span title="a > b">hi</span><!--hide--><script>if(a<b){}</script><style>x</style><noscript>no</noscript><div>&eacute;&NotEqualTilde;&#x41;&#66;</div>"#
        ),
        "5 < 10 and 20 > 15\nhi\né≂\u{338}AB"
    );
}
