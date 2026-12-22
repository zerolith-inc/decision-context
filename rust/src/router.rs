use crate::*;
impl Thresholds {
    pub fn validate(self) -> Result<Self, Error> {
        if (0.0..=1.0).contains(&self.accept) && (0.0..=self.accept).contains(&self.reject) {
            Ok(self)
        } else {
            Err(Error::Invalid("invalid_thresholds"))
        }
    }
    pub fn resolve(self, o: Option<Override>) -> Self {
        let o = o.unwrap_or_default();
        Self {
            accept: o.accept.unwrap_or(self.accept),
            reject: o.reject.unwrap_or(self.reject),
        }
    }
    pub(crate) fn status(self, a: &RawAnswer) -> DecisionStatus {
        use DecisionStatus::*;
        let v = match a {
            RawAnswer::Refusal { .. } => return Refusal,
            RawAnswer::Noul { noul } => noul,
            RawAnswer::Choice { confidence, .. } | RawAnswer::Score { confidence, .. } => {
                confidence
            }
        };
        if *v >= self.accept {
            Accepted
        } else if *v <= self.reject {
            Rejected
        } else {
            Uncertain
        }
    }
}
pub fn route(
    q: &Questions,
    mut answers: Map<RawAnswer>,
    defaults: Thresholds,
    request: Option<Override>,
) -> Result<Map<RoutedAnswer>, Error> {
    q.iter()
        .map(|(k, v)| {
            let thresholds = defaults.resolve(request).resolve(v.thresholds).validate()?;
            let answer = answers.remove(k).ok_or(Error::Protocol)?;
            Ok((
                k.clone(),
                RoutedAnswer {
                    status: thresholds.status(&answer),
                    thresholds,
                    answer,
                },
            ))
        })
        .collect()
}
